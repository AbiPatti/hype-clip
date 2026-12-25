// Package hype is the service that turns chat into scores and spikes.
package hype

import (
	"context"

	"github.com/AbiPatti/hype-clip/internal/score"
)

// Spike is a moment worth clipping.
type Spike struct {
	score.Sample
	Top string // the word most people used, or ""
}

// Scorer adds what people were saying to the engine's numbers. Not safe for concurrent use.
type Scorer struct {
	engine *score.Engine
	recent *recentChat
}

func NewScorer(cfg score.Config, store score.Store) *Scorer {
	return &Scorer{engine: score.NewEngine(cfg, store), recent: newRecent(cfg.Window)}
}

// Score is score.Engine.Score, plus the spikes among the samples.
func (s *Scorer) Score(ctx context.Context, sec score.Second) ([]score.Sample, []Spike, error) {
	samples, err := s.engine.Score(ctx, sec)
	if err != nil || len(samples) == 0 {
		return nil, nil, err
	}
	for _, m := range sec.Messages {
		s.recent.add(m)
	}
	var spikes []Spike
	for _, x := range samples {
		if x.Spike {
			spikes = append(spikes, Spike{x, s.recent.top(x.Channel, x.At)})
		}
	}
	return samples, spikes, nil
}
