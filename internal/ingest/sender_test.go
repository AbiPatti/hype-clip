package ingest

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/AbiPatti/hype-clip/rpc/hypepb"
)

// scripted answers every delivery with the next step, and repeats the last one.
type scripted struct {
	hypepb.HypeService
	steps []func(context.Context) error
	got   map[int64]bool
}

func (h *scripted) IngestBatch(ctx context.Context, r *hypepb.IngestBatchRequest) (*hypepb.IngestBatchResponse, error) {
	step := h.steps[0]
	if len(h.steps) > 1 {
		h.steps = h.steps[1:]
	}
	if err := step(ctx); err != nil {
		return nil, err
	}
	for _, s := range r.Seconds {
		h.got[s.Unix] = true
	}
	return &hypepb.IngestBatchResponse{}, nil
}

// What was held during an outage must not be thrown away because ingest stops before it has noticed
// that hype is back.
func TestStopDeliversWhatIsHeld(t *testing.T) {
	refuse := func(context.Context) error { return errors.New("connection refused") }
	accept := func(context.Context) error { return nil }
	hang := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }

	for name, c := range map[string]struct {
		steps []func(context.Context) error
		run   time.Duration
		left  int
		stop  time.Duration // the longest stopping may take
	}{
		"hype came back during the wait to retry": {[]func(context.Context) error{refuse, accept}, 1100 * time.Millisecond, 0, 0},
		"stopped while hype was answering":        {[]func(context.Context) error{refuse, hang, accept}, 1400 * time.Millisecond, 0, 0},
		"hype is still down":                      {[]func(context.Context) error{refuse}, 1100 * time.Millisecond, 1, 0},
		"hype is frozen":                          {[]func(context.Context) error{hang}, 1100 * time.Millisecond, 1, 2 * time.Second},
		"stopped as a second ends":                {[]func(context.Context) error{accept}, 3 * time.Second, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				begin := time.Now()
				b := NewBuffer([]string{"c"}, begin)
				b.SetConnected(true, begin.Add(-2*time.Second))
				h := &scripted{steps: c.steps, got: map[int64]bool{}}
				s := &Sender{Buffer: b, Hype: h, Log: slog.New(slog.DiscardHandler)}
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan struct{})
				go func() { s.Run(ctx); close(done) }()

				time.Sleep(c.run)
				cancel()
				stopping := time.Now()
				<-done
				if took := time.Since(stopping); took > c.stop {
					t.Errorf("stopping took %v, want at most %v", took, c.stop)
				}
				synctest.Wait()
				if left, _ := b.Held(); left != c.left {
					t.Errorf("%d seconds left behind, want %d", left, c.left)
				}
				if want := int(c.run/time.Second) - c.left; len(h.got) != want {
					t.Errorf("%d seconds delivered, want %d", len(h.got), want)
				}
			})
		})
	}
}
