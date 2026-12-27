// Package hype is the service that turns chat into scores and spikes.
package hype

import (
	"context"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
	"github.com/AbiPatti/hype-clip/internal/score"
	"github.com/AbiPatti/hype-clip/rpc/hypepb"
)

// maxWords is how many words describe a channel's chat at one second.
const maxWords = 12

// Spike is a moment worth clipping.
type Spike struct {
	score.Sample
	TopWord   string // the word most people used, or ""
	TopCount  int    // messages containing it
	ChannelID string
	// Trigger is the first message of the stretch that confirmed the spike. Latency is measured from
	// it, which overstates rather than flatters. Zero just after a restart.
	Trigger chat.Message
	FoundAt time.Time
}

// Scorer adds what people were saying to the engine's numbers. Not safe for concurrent use.
type Scorer struct {
	engine *score.Engine
	recent *recentChat
	words  map[string][]Word // for each channel in the second just scored
	ids    map[string]string // channel login to ID
	hold   time.Duration
	limit  float64 // the score that counts as hype
}

func NewScorer(cfg score.Config, store score.Store) *Scorer {
	return &Scorer{engine: score.NewEngine(cfg, store), recent: newRecent(cfg.Window), ids: map[string]string{},
		hold: time.Duration(cfg.Hold) * time.Second, limit: cfg.Threshold}
}

// Score is score.Engine.Score, plus the spikes among the samples.
func (s *Scorer) Score(ctx context.Context, sec score.Second) ([]score.Sample, []Spike, error) {
	samples, err := s.engine.Score(ctx, sec)
	if err != nil || len(samples) == 0 {
		return nil, nil, err
	}
	said := make(map[string][]chat.Message, len(samples))
	for _, m := range sec.Messages {
		said[m.ChannelLogin] = append(said[m.ChannelLogin], m)
		s.ids[m.ChannelLogin] = m.ChannelID
	}
	s.words = s.recent.addAll(samples, said)
	var spikes []Spike
	for _, x := range samples {
		if x.Spike {
			word, count := top(s.words[x.Channel])
			spikes = append(spikes, Spike{
				Sample:    x,
				TopWord:   word,
				TopCount:  count,
				ChannelID: s.ids[x.Channel],
				Trigger:   s.recent.firstSince(x.Channel, x.At.Add(-s.hold)),
				FoundAt:   time.Now(),
			})
		}
	}
	return samples, spikes, nil
}

// readings describes the second just scored, with what people were saying.
func (s *Scorer) readings(samples []score.Sample) *hypepb.Readings {
	out := &hypepb.Readings{Threshold: s.limit}
	for _, x := range samples {
		r := &hypepb.Reading{Score: toProto(x), Spike: x.Spike}
		for _, w := range s.words[x.Channel] {
			r.Words = append(r.Words, &hypepb.Word{Text: w.Text, Count: int32(w.Count), EmoteId: w.EmoteID})
		}
		out.Readings = append(out.Readings, r)
	}
	return out
}
