// Package playback runs recorded chat through the real scoring service as if it were happening now.
package playback

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
	"github.com/AbiPatti/hype-clip/internal/emotes"
	"github.com/AbiPatti/hype-clip/internal/ingest"
	"github.com/AbiPatti/hype-clip/internal/record"
	"github.com/AbiPatti/hype-clip/internal/score"
	"github.com/AbiPatti/hype-clip/rpc/hypepb"
)

// leadIn is how much chat is scored at once before the start, so channels have a baseline and the
// chart has a past.
const leadIn = 360

type channel struct {
	name        string
	first, last int64
}

// Recording is one day of chat from every channel recorded that day.
type Recording struct {
	Channels []string
	Messages int
	Start    time.Time // where playing starts
	End      time.Time
	Warnings []string

	channels []channel
	seconds  map[int64][]chat.Message
}

// Load reads <dir>/*/<day>.jsonl. from is a local time such as "17:35", or "" for as early as possible.
func Load(ctx context.Context, dir, day, from string) (*Recording, error) {
	if _, err := time.Parse(time.DateOnly, day); err != nil {
		return nil, fmt.Errorf("%q is not a day like 2026-12-24", day)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*", day+".jsonl"))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("nothing was recorded on %s in %s%s", day, dir, recordedDays(dir))
	}

	r := &Recording{seconds: map[int64][]chat.Message{}}
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		errs []error
	)
	for _, path := range files {
		wg.Go(func() {
			msgs, warning, err := loadFile(ctx, path)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			if warning != "" {
				r.Warnings = append(r.Warnings, warning)
			}
			if len(msgs) == 0 {
				return
			}
			c := channel{name: msgs[0].ChannelLogin, first: msgs[0].ReceivedAt.Unix(), last: msgs[len(msgs)-1].ReceivedAt.Unix()}
			r.channels = append(r.channels, c)
			r.Channels = append(r.Channels, c.name)
			r.Messages += len(msgs)
			for _, m := range msgs {
				sec := m.ReceivedAt.Unix()
				r.seconds[sec] = append(r.seconds[sec], m)
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	if len(r.channels) == 0 {
		return nil, fmt.Errorf("the recordings from %s are empty", day)
	}
	slices.Sort(r.Channels)

	first, last := r.channels[0].first, r.channels[0].last
	for _, c := range r.channels {
		first, last = min(first, c.first), max(last, c.last)
	}
	r.End = time.Unix(last+1, 0)
	r.Start = time.Unix(min(first+leadIn, last), 0)
	if from != "" {
		if r.Start, err = clock(from, time.Unix(first, 0)); err != nil {
			return nil, err
		}
		if !r.Start.Before(r.End) {
			return nil, fmt.Errorf("%s is outside the recording, which runs from %s to %s",
				from, time.Unix(first, 0).Format("15:04"), r.End.Format("15:04"))
		}
	}
	return r, nil
}

// clock finds the first time at or after begin that a clock shows hhmm.
func clock(hhmm string, begin time.Time) (time.Time, error) {
	t, err := time.Parse("15:04", hhmm)
	if err != nil {
		return time.Time{}, fmt.Errorf("%q is not a time like 17:35", hhmm)
	}
	y, m, d := begin.Date()
	at := time.Date(y, m, d, t.Hour(), t.Minute(), 0, 0, begin.Location())
	if at.Before(begin.Truncate(time.Minute)) {
		at = at.AddDate(0, 0, 1)
	}
	return at, nil
}

func loadFile(ctx context.Context, path string) (msgs []chat.Message, warning string, err error) {
	if _, err = record.ReadFile(path, func(m chat.Message) error {
		msgs = append(msgs, m)
		return ctx.Err()
	}); err != nil || len(msgs) == 0 {
		return nil, "", err
	}
	set, err := emotes.Load(ctx, msgs[0].ChannelID)
	if err != nil {
		warning = fmt.Sprintf("some emotes unavailable for %s: %v", msgs[0].ChannelLogin, err)
	}
	for i := range msgs {
		set.Tag(&msgs[i])
	}
	return msgs, warning, nil
}

func recordedDays(dir string) string {
	files, _ := filepath.Glob(filepath.Join(dir, "*", "????-??-??.jsonl"))
	var days []string
	for _, f := range files {
		days = append(days, strings.TrimSuffix(filepath.Base(f), ".jsonl"))
	}
	slices.Sort(days)
	if days = slices.Compact(days); len(days) == 0 {
		return ""
	}
	return " (recorded days: " + strings.Join(days, ", ") + ")"
}

// Play delivers the chat in real time, with every time moved to the present, until the recording or
// ctx ends. ready is called once the lead-in has been scored.
func (r *Recording) Play(ctx context.Context, to hypepb.HypeService, ready func()) error {
	begin := time.Now().Unix()
	shift := begin - r.Start.Unix()
	for sec := r.Start.Unix() - leadIn; sec < r.End.Unix(); sec++ {
		if sec == r.Start.Unix() {
			ready()
		}
		if wait := time.Until(time.Unix(sec+shift+1, 0)); sec >= r.Start.Unix() && wait > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
		}
		s := r.second(sec, shift)
		if len(s.Channels) == 0 {
			continue
		}
		if _, err := to.IngestBatch(ctx, ingest.ToProto([]score.Second{s})); err != nil {
			return err
		}
	}
	return nil
}

func (r *Recording) second(sec, shift int64) score.Second {
	s := score.Second{Unix: sec + shift}
	for _, c := range r.channels {
		if sec >= c.first && sec <= c.last {
			s.Channels = append(s.Channels, c.name)
		}
	}
	by := time.Duration(shift) * time.Second
	for _, m := range r.seconds[sec] {
		m.SentAt, m.ReceivedAt = m.SentAt.Add(by), m.ReceivedAt.Add(by)
		s.Messages = append(s.Messages, m)
	}
	return s
}
