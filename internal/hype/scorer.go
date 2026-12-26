// Package hype is the service that turns chat into scores and spikes.
package hype

import (
	"context"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
	"github.com/AbiPatti/hype-clip/internal/score"
)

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
	ids    map[string]string // channel login to ID
	hold   time.Duration
}

func NewScorer(cfg score.Config, store score.Store) *Scorer {
	return &Scorer{engine: score.NewEngine(cfg, store), recent: newRecent(cfg.Window), ids: map[string]string{},
		hold: time.Duration(cfg.Hold) * time.Second}
}

// Score is score.Engine.Score, plus the spikes among the samples.
func (s *Scorer) Score(ctx context.Context, sec score.Second) ([]score.Sample, []Spike, error) {
	samples, err := s.engine.Score(ctx, sec)
	if err != nil || len(samples) == 0 {
		return nil, nil, err
	}
	for _, m := range sec.Messages {
		s.recent.add(m)
		s.ids[m.ChannelLogin] = m.ChannelID
	}
	var spikes []Spike
	for _, x := range samples {
		if x.Spike {
			word, count := s.recent.top(x.Channel, x.At)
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
