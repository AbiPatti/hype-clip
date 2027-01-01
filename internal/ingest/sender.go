package ingest

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/twitchtv/twirp"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/AbiPatti/hype-clip/internal/metrics"
	"github.com/AbiPatti/hype-clip/internal/score"
	"github.com/AbiPatti/hype-clip/rpc/hypepb"
)

const (
	batchSeconds  = 30
	batchMessages = 5000
	callTimeout   = 5 * time.Second
	minBackoff    = 250 * time.Millisecond
	maxBackoff    = 2 * time.Second
	reportEvery   = 10 * time.Second
)

// Sender delivers a Buffer to the hype service in order, one batch at a time.
type Sender struct {
	Buffer *Buffer
	Hype   hypepb.HypeService
	Log    *slog.Logger

	down     bool
	messages int
}

// Run closes seconds as they end and sends them until ctx is cancelled, then makes one last attempt.
func (s *Sender) Run(ctx context.Context) {
	var clock sync.WaitGroup
	clock.Go(func() {
		for {
			now := time.Now()
			select {
			case <-ctx.Done():
				return
			case <-time.After(now.Truncate(time.Second).Add(time.Second).Sub(now)):
				s.Buffer.Close(time.Now())
			}
		}
	})

	report := time.NewTicker(reportEvery)
	defer report.Stop()
	backoff := minBackoff
	for {
		select {
		case <-ctx.Done():
			clock.Wait() // or it could queue one more second after the last attempt
			s.Buffer.Close(time.Now())
			last, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			// Even if hype was down a moment ago: it may be back, and this is the last chance.
			for s.send(last) {
			}
			if waiting, _ := s.Buffer.Held(); waiting > 0 {
				s.Log.Warn("stopped with chat that hype never received", "seconds", waiting)
			}
			return
		case <-report.C:
			s.report()
		case <-s.Buffer.ready:
			for s.send(ctx) {
				backoff = minBackoff
			}
			if !s.down || ctx.Err() != nil {
				continue
			}
			select {
			case <-ctx.Done():
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, maxBackoff)
			s.Buffer.wake()
		}
	}
}

// send delivers one batch and reports whether it is worth trying the next.
func (s *Sender) send(ctx context.Context) bool {
	batch := s.Buffer.Peek(batchSeconds, batchMessages)
	if len(batch) == 0 {
		return false
	}
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	_, err := s.Hype.IngestBatch(callCtx, ToProto(batch))
	var te twirp.Error
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return false
	case errors.As(err, &te) && te.Code() == twirp.InvalidArgument:
		// Sending it again would fail the same way and block everything behind it.
		s.Log.Error("hype rejected a batch, skipping it", "seconds", len(batch), "err", err)
		s.Buffer.Done(batch[len(batch)-1].Unix)
		return true
	default:
		metrics.Failed.Inc()
		if !s.down {
			s.Log.Warn("can't deliver to hype, holding chat until it's back", "err", err)
		}
		s.down = true
		return false
	}
	if s.down {
		s.down = false
		waiting, _ := s.Buffer.Held()
		s.Log.Info("hype is back, sending what was held", "seconds", waiting)
	}
	for _, sec := range batch {
		s.messages += len(sec.Messages)
		metrics.Delivered.Add(float64(len(sec.Messages)))
		metrics.Since(metrics.Delivery, time.Unix(sec.Unix+1, 0))
	}
	s.Buffer.Done(batch[len(batch)-1].Unix)
	return true
}

func (s *Sender) report() {
	waiting, dropped := s.Buffer.Held()
	args := []any{"messages", s.messages, "holding_seconds", waiting}
	if dropped > 0 {
		args = append(args, "dropped_seconds", dropped)
	}
	s.Log.Info("delivered", args...)
	s.messages = 0
}

// ToProto is the request that delivers these seconds.
func ToProto(batch []score.Second) *hypepb.IngestBatchRequest {
	req := &hypepb.IngestBatchRequest{}
	for _, sec := range batch {
		p := &hypepb.Second{Unix: sec.Unix, Channels: sec.Channels}
		for _, m := range sec.Messages {
			pm := &hypepb.ChatMessage{
				Id:           m.ID,
				ChannelId:    m.ChannelID,
				ChannelLogin: m.ChannelLogin,
				UserId:       m.UserID,
				UserLogin:    m.UserLogin,
				UserName:     m.UserName,
				Text:         m.Text,
				SentAt:       timestamppb.New(m.SentAt),
				ReceivedAt:   timestamppb.New(m.ReceivedAt),
			}
			for _, e := range m.Emotes {
				pm.Emotes = append(pm.Emotes, &hypepb.Emote{Id: e.ID, Name: e.Name})
			}
			p.Messages = append(p.Messages, pm)
		}
		req.Seconds = append(req.Seconds, p)
	}
	return req
}
