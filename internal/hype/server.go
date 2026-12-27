package hype

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/twitchtv/twirp"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/AbiPatti/hype-clip/internal/chat"
	"github.com/AbiPatti/hype-clip/internal/metrics"
	"github.com/AbiPatti/hype-clip/internal/score"
	"github.com/AbiPatti/hype-clip/rpc/hypepb"
)

const (
	// maxAhead rejects seconds from a badly wrong clock. Counting them would make every correct
	// second after them look like a repeat.
	maxAhead = time.Minute
	// scoreTimeout keeps a stuck Redis from holding a request open.
	scoreTimeout = 3 * time.Second
)

// Server implements hypepb.HypeService.
type Server struct {
	// OnSpike, if set before serving, is called for each spike. It must not block.
	OnSpike func(Spike)
	// OnReadings, if set before serving, is called for each scored second. It must not block.
	OnReadings func(*hypepb.Readings)

	mu     sync.Mutex // the scorer needs seconds one at a time, in order
	scorer *Scorer

	viewMu sync.Mutex // separate, so reading scores never waits for Redis
	latest map[string]score.Sample
	spikes []Spike
	behind time.Duration
}

func NewServer(scorer *Scorer) *Server {
	return &Server{scorer: scorer, latest: map[string]score.Sample{}}
}

func (s *Server) IngestBatch(ctx context.Context, req *hypepb.IngestBatchRequest) (*hypepb.IngestBatchResponse, error) {
	defer metrics.Since(metrics.Batch, time.Now())
	latestAllowed := time.Now().Add(maxAhead).Unix()
	for _, sec := range req.Seconds {
		switch {
		case sec.Unix <= 0:
			return nil, twirp.InvalidArgumentError("seconds.unix", "is required")
		case sec.Unix > latestAllowed:
			return nil, twirp.InvalidArgumentError("seconds.unix", "is in the future; check the sender's clock")
		case slices.Contains(sec.Channels, ""):
			return nil, twirp.InvalidArgumentError("seconds.channels", "must not contain an empty name")
		}
	}

	// Converted before waiting for the lock, so other batches aren't held up by it.
	seconds := make([]score.Second, len(req.Seconds))
	for i, sec := range req.Seconds {
		seconds[i] = fromProto(sec)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, scoreTimeout)
	defer cancel()
	resp := &hypepb.IngestBatchResponse{}
	for _, sec := range seconds {
		samples, spikes, err := s.scorer.Score(ctx, sec)
		if err != nil {
			// Seconds before this one are saved, and will be skipped when the batch is sent again.
			return nil, twirp.Unavailable.Error(err.Error())
		}
		if len(samples) > 0 {
			resp.NewSeconds++
			metrics.Scored.Add(float64(len(sec.Messages)))
			s.remember(samples, spikes)
			if s.OnReadings != nil {
				s.OnReadings(s.scorer.readings(samples))
			}
			for _, x := range spikes {
				if s.OnSpike != nil {
					s.OnSpike(x)
				}
			}
		}
	}
	return resp, nil
}

func (s *Server) remember(samples []score.Sample, spikes []Spike) {
	s.viewMu.Lock()
	defer s.viewMu.Unlock()
	for _, x := range samples {
		s.latest[x.Channel] = x
	}
	s.spikes = append(s.spikes, spikes...)
	s.behind = max(s.behind, time.Since(samples[0].At))
}

func (s *Server) GetScores(_ context.Context, req *hypepb.GetScoresRequest) (*hypepb.GetScoresResponse, error) {
	resp := &hypepb.GetScoresResponse{}
	for _, x := range s.Latest() {
		if len(req.Channels) > 0 && !slices.Contains(req.Channels, x.Channel) {
			continue
		}
		resp.Scores = append(resp.Scores, toProto(x))
	}
	return resp, nil
}

// Latest returns the newest sample of every channel, sorted by name.
func (s *Server) Latest() []score.Sample {
	s.viewMu.Lock()
	defer s.viewMu.Unlock()
	out := make([]score.Sample, 0, len(s.latest))
	for _, x := range s.latest {
		out = append(out, x)
	}
	slices.SortFunc(out, func(a, b score.Sample) int { return strings.Compare(a.Channel, b.Channel) })
	return out
}

// Drain returns the spikes since the last call, and how late the most delayed second arrived.
func (s *Server) Drain() (spikes []Spike, behind time.Duration) {
	s.viewMu.Lock()
	defer s.viewMu.Unlock()
	spikes, behind = s.spikes, s.behind
	s.spikes, s.behind = nil, 0
	return spikes, behind
}

func toProto(x score.Sample) *hypepb.Score {
	return &hypepb.Score{
		Channel:    x.Channel,
		At:         timestamppb.New(x.At),
		Ready:      x.Ready,
		Score:      x.Score,
		Rate:       x.Rate,
		Normal:     x.Normal,
		EmoteShare: x.EmoteShare,
		Chatters:   int32(x.Chatters),
	}
}

func fromProto(p *hypepb.Second) score.Second {
	s := score.Second{Unix: p.Unix, Channels: p.Channels, Messages: make([]chat.Message, len(p.Messages))}
	for i, m := range p.Messages {
		s.Messages[i] = chat.Message{
			ID:           m.Id,
			ChannelID:    m.ChannelId,
			ChannelLogin: m.ChannelLogin,
			UserID:       m.UserId,
			UserLogin:    m.UserLogin,
			UserName:     m.UserName,
			Text:         m.Text,
			SentAt:       m.SentAt.AsTime(),
			ReceivedAt:   m.ReceivedAt.AsTime(),
		}
		for _, e := range m.Emotes {
			s.Messages[i].Emotes = append(s.Messages[i].Emotes, chat.Emote{ID: e.Id, Name: e.Name})
		}
	}
	return s
}
