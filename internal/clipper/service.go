package clipper

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/twitchtv/twirp"

	"github.com/AbiPatti/hype-clip/internal/twitch"
	"github.com/AbiPatti/hype-clip/rpc/clipperpb"
)

const (
	// Twitch keeps recording for about this long after we ask, and the clip ends there.
	tail = 5 * time.Second
	// How much of the stream before the spike we want: chat only reacts after something happened.
	lead = 25 * time.Second
	// The longest clip Twitch publishes.
	maxLength = 60 * time.Second
	// At this age the longest clip still starts 15 seconds before the spike. Any older, and it would
	// show the reaction without what caused it.
	maxAge = 40 * time.Second

	askTimeout = 5 * time.Second
	minBackoff = 500 * time.Millisecond
	maxBackoff = 4 * time.Second
	// Twitch's docs say 15 seconds in one place and 60 in another. Waiting longer costs nothing.
	confirmFor   = 60 * time.Second
	confirmEvery = time.Second

	// Spikes closer together than this would produce clips of mostly the same video.
	minGap = 30 * time.Second
	// maxAhead rejects spikes from a badly wrong clock.
	maxAhead = time.Minute

	defaultList = 50
	maxList     = 500
)

// Twitch is the part of the API clipping needs. *twitch.Helix implements it.
type Twitch interface {
	UsersByLogin(ctx context.Context, logins []string) ([]twitch.User, error)
	CreateClip(ctx context.Context, broadcasterID, title string, length time.Duration) (id string, err error)
	ClipsByID(ctx context.Context, ids ...string) ([]twitch.Clip, error)
	ClipsBetween(ctx context.Context, broadcasterID string, from, to time.Time) ([]twitch.Clip, error)
}

// Service implements clipperpb.ClipperService. Moments are written down before they are accepted, so
// one that was interrupted continues after a restart.
type Service struct {
	Twitch  Twitch
	UserID  string // the account clips are made under
	Journal *Journal
	Log     *slog.Logger
	// MaxPerHour limits how many public clips a mistake can create.
	MaxPerHour int
	// OnChange, if set before Start, is called with every new state of a clip. It must not block.
	OnChange func(*clipperpb.Clip)
	// OnReady, if set before Start, is called with every ready clip, and at Start with those from earlier
	// runs, oldest first. It must not block.
	OnReady func(Clip)

	ctx  context.Context // ends the background work
	mu   sync.Mutex      // makes "is this moment new?" and saving it one step
	jobs sync.WaitGroup
}

// Start resumes unfinished moments. Background work stops when ctx ends; Wait returns once it has.
func (s *Service) Start(ctx context.Context) {
	s.ctx = ctx
	for _, c := range slices.Backward(s.Journal.All()) {
		if c.Status == Ready && s.OnReady != nil {
			s.OnReady(c)
		}
		if c.working() {
			s.Log.Info("continuing an unfinished clip", "id", c.ID, "status", c.Status)
			s.jobs.Go(func() { s.work(c) })
		}
	}
}

func (s *Service) Wait() { s.jobs.Wait() }

func (s *Service) CreateClip(_ context.Context, r *clipperpb.CreateClipRequest) (*clipperpb.Clip, error) {
	r.ChannelLogin = strings.ToLower(strings.TrimSpace(r.ChannelLogin))
	switch {
	case r.ChannelLogin == "":
		return nil, twirp.RequiredArgumentError("channel_login")
	case r.SpikeAt == nil:
		return nil, twirp.RequiredArgumentError("spike_at")
	case !r.SpikeAt.IsValid():
		return nil, twirp.InvalidArgumentError("spike_at", "is not a valid time")
	case time.Until(r.SpikeAt.AsTime()) > maxAhead:
		return nil, twirp.InvalidArgumentError("spike_at", "is in the future; check the sender's clock")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return nil, twirp.Unavailable.Error("shutting down")
	}
	c := fromRequest(r)
	if known, ok := s.Journal.Get(c.ID); ok {
		return known.toProto(), nil
	}
	c.AcceptedAt = time.Now().UTC()
	c.Status = Creating
	if c.AcceptedAt.Sub(c.SpikeAt) > maxAge {
		c.Status, c.Reason = Missed, tooOld(c.AcceptedAt.Sub(c.SpikeAt))
	} else if reason := s.shouldSkip(c); reason != "" {
		c.Status, c.Reason = Skipped, reason
	}
	// If saving fails the moment is still in memory and being worked on, so refusing it would be wrong.
	s.save(c)
	if c.working() {
		s.jobs.Go(func() { s.work(c) })
	} else {
		s.report(c)
	}
	return c.toProto(), nil
}

func (s *Service) ListClips(_ context.Context, r *clipperpb.ListClipsRequest) (*clipperpb.ListClipsResponse, error) {
	limit := int(r.Limit)
	if limit <= 0 {
		limit = defaultList
	}
	limit = min(limit, maxList)
	resp := &clipperpb.ListClipsResponse{DryRun: s.dryRun()}
	for _, c := range s.Journal.All() {
		if len(resp.Clips) == limit {
			break
		}
		if len(r.Channels) == 0 || slices.Contains(r.Channels, c.Channel) {
			resp.Clips = append(resp.Clips, c.toProto())
		}
	}
	return resp, nil
}

func (s *Service) dryRun() bool {
	_, ok := s.Twitch.(*DryRun)
	return ok
}

func (s *Service) shouldSkip(c Clip) string {
	lastHour := 0
	for _, o := range s.Journal.All() {
		if !o.working() && o.Status != Ready {
			continue
		}
		if o.Channel == c.Channel && o.SpikeAt.Sub(c.SpikeAt).Abs() < minGap {
			return "overlaps " + o.ID
		}
		if c.AcceptedAt.Sub(o.AcceptedAt) < time.Hour {
			lastHour++
		}
	}
	if lastHour >= s.MaxPerHour {
		return fmt.Sprintf("hourly limit of %d clips reached", s.MaxPerHour)
	}
	return ""
}

// work takes a moment from wherever it stopped to a final status. If the service is stopping it
// leaves the moment as it is, to be continued next time.
func (s *Service) work(c Clip) {
	if c.Status == Creating {
		s.create(&c)
	}
	if c.Status == Processing {
		s.confirm(&c)
	}
	if !c.working() {
		s.report(c)
	}
}

func (s *Service) create(c *Clip) {
	var lastErr error
	backoff := minBackoff
	for {
		age := time.Since(c.SpikeAt)
		if age > maxAge {
			s.giveUp(c, lastErr)
			return
		}
		wait := backoff
		err := s.ask(c, age)
		if s.ctx.Err() != nil && c.Status == Creating {
			return
		}
		if err == nil {
			s.save(*c)
			return
		}
		var apiErr *twitch.APIError
		if errors.As(err, &apiErr) {
			switch {
			case apiErr.Status == http.StatusTooManyRequests:
				wait = max(wait, time.Until(apiErr.RetryAt))
			case apiErr.Status < 500:
				c.Status, c.Reason = Refused, apiErr.Message
				s.save(*c)
				return
			}
		}
		lastErr = err
		s.Log.Warn("asking Twitch again", "id", c.ID, "in", wait.Round(time.Millisecond), "err", err)
		if !s.sleep(wait) {
			return
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

// ask makes one attempt. Without a clear answer it is repeated anyway: an extra clip can be removed
// later, but a moment that was never captured is gone.
func (s *Service) ask(c *Clip, age time.Duration) error {
	ctx, cancel := context.WithTimeout(s.ctx, askTimeout)
	defer cancel()
	if c.ChannelID == "" {
		users, err := s.Twitch.UsersByLogin(ctx, []string{c.Channel})
		if err != nil {
			return err
		}
		if len(users) == 0 {
			return &twitch.APIError{Status: http.StatusNotFound, Message: "unknown channel: " + c.Channel}
		}
		c.ChannelID = users[0].ID
	}
	if c.AskedAt.IsZero() {
		c.AskedAt = time.Now().UTC()
	}
	// Written down before asking: if we crash before the answer, a clip may exist.
	unsure := c.Unsure
	c.Unsure = true
	s.save(*c)

	id, err := s.Twitch.CreateClip(ctx, c.ChannelID, "Chat went wild", min(lead+age+tail, maxLength))
	var apiErr *twitch.APIError
	if err == nil || errors.As(err, &apiErr) && apiErr.Status < 500 {
		c.Unsure = unsure
	}
	if err != nil {
		return err
	}
	c.TwitchID, c.CreatedAt, c.Status = id, time.Now().UTC(), Processing
	return nil
}

// giveUp ends a moment that has become too old to ask for, unless an unanswered request worked.
func (s *Service) giveUp(c *Clip, lastErr error) {
	if c.Unsure {
		var found []twitch.Clip
		// A clip takes a few seconds to show up.
		for range 5 {
			var err error
			if found, err = s.ours(*c); err != nil && s.ctx.Err() == nil {
				s.Log.Warn("can't check for a clip Twitch may have made", "id", c.ID, "err", err)
			}
			if len(found) > 0 {
				break
			}
			if !s.sleep(3 * time.Second) {
				return
			}
		}
		if len(found) > 0 {
			c.TwitchID, c.CreatedAt, c.Status = found[0].ID, found[0].CreatedAt, Processing
			s.save(*c)
			return
		}
		c.Status, c.Reason = Failed, "Twitch never answered"
	} else {
		c.Status, c.Reason = Missed, tooOld(time.Since(c.SpikeAt))
	}
	if lastErr != nil {
		c.Reason += ": " + lastErr.Error()
	}
	s.save(*c)
}

// confirm waits for the clip to exist. Creating one only starts the process.
func (s *Service) confirm(c *Clip) {
	for {
		if !s.sleep(confirmEvery) {
			return
		}
		ctx, cancel := context.WithTimeout(s.ctx, askTimeout)
		clips, err := s.Twitch.ClipsByID(ctx, c.TwitchID)
		cancel()
		if s.ctx.Err() != nil {
			return
		}
		if err == nil && len(clips) > 0 {
			t := clips[0]
			c.URL, c.EmbedURL, c.ThumbnailURL, c.Duration = t.URL, t.EmbedURL, t.ThumbnailURL, t.Duration
			c.Status, c.ReadyAt = Ready, time.Now().UTC()
			break
		}
		if time.Since(c.CreatedAt) > confirmFor {
			c.Status, c.Reason = Failed, "Twitch never finished the clip"
			if err != nil {
				c.Reason += ": " + err.Error()
			}
			break
		}
	}
	// Saved first, because looking for copies is optional and can be slow.
	s.save(*c)
	if c.Status == Ready && c.Unsure {
		found, err := s.ours(*c)
		if err != nil {
			s.Log.Warn("can't check for accidental copies", "id", c.ID, "err", err)
		}
		for _, t := range found {
			if t.ID != c.TwitchID {
				c.Extras = append(c.Extras, t.URL)
			}
		}
		if len(c.Extras) > 0 {
			s.save(*c)
		}
	}
	if c.Status == Ready && s.OnReady != nil {
		s.OnReady(*c)
	}
}

// ours finds clips our account made of this channel while we were asking for this one.
func (s *Service) ours(c Clip) ([]twitch.Clip, error) {
	ctx, cancel := context.WithTimeout(s.ctx, askTimeout)
	defer cancel()
	// Padded because created_at is Twitch's clock.
	clips, err := s.Twitch.ClipsBetween(ctx, c.ChannelID, c.AskedAt.Add(-tail), c.SpikeAt.Add(maxAge+2*tail))
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, o := range s.Journal.All() {
		if o.ID != c.ID {
			known[o.TwitchID] = true
		}
	}
	return slices.DeleteFunc(clips, func(t twitch.Clip) bool { return t.CreatorID != s.UserID || known[t.ID] }), nil
}

func (s *Service) save(c Clip) {
	if err := s.Journal.Save(c); err != nil {
		s.Log.Error("can't write the clip to disk; it will be forgotten on restart", "id", c.ID, "err", err)
	}
	if s.OnChange != nil {
		s.OnChange(c.toProto())
	}
}

func (s *Service) sleep(d time.Duration) bool {
	select {
	case <-s.ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

func (s *Service) report(c Clip) {
	args := []any{"channel", c.Channel, "score", fmt.Sprintf("%.1f", c.Score)}
	if c.Status != Ready {
		s.Log.Warn("no clip: "+string(c.Status), append(args, "reason", c.Reason)...)
		return
	}
	args = append(args, "url", c.URL, "seconds", c.Duration)
	start := c.ChatReceivedAt
	if start.IsZero() {
		start = c.SpikeAt
	}
	args = append(args, "chat_to_created", c.CreatedAt.Sub(start).Round(time.Millisecond),
		"twitch_answer", c.CreatedAt.Sub(c.AskedAt).Round(time.Millisecond),
		"viewable_after", c.ReadyAt.Sub(c.CreatedAt).Round(time.Millisecond))
	if len(c.Extras) > 0 {
		args = append(args, "copies_to_delete", c.Extras)
	}
	s.Log.Info("clip ready", args...)
}

func tooOld(age time.Duration) string {
	return fmt.Sprintf("the spike was already %.0fs old; Twitch can only capture about %.0fs back", age.Seconds(), maxAge.Seconds())
}
