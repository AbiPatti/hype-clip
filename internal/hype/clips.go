package hype

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/twitchtv/twirp"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/AbiPatti/hype-clip/rpc/clipperpb"
)

const (
	clipTimeout    = 3 * time.Second
	clipMinBackoff = 250 * time.Millisecond
	clipMaxBackoff = 5 * time.Second
	// The clipper records spikes that are too late to clip, so keep offering them for a while.
	clipGiveUp = 10 * time.Minute
)

// ClipSender hands spikes to the clipper in the background, so a slow or absent clipper never holds
// up scoring. The clipper recognizes a repeated spike, so retrying is safe.
type ClipSender struct {
	ctx     context.Context // ends retries
	clipper clipperpb.ClipperService

	mu      sync.Mutex
	down    bool
	waiting int
	notes   []string
}

func NewClipSender(ctx context.Context, clipper clipperpb.ClipperService) *ClipSender {
	return &ClipSender{ctx: ctx, clipper: clipper}
}

// Send returns at once.
func (c *ClipSender) Send(s Spike) {
	c.mu.Lock()
	c.waiting++
	c.mu.Unlock()
	// The cooldown limits spikes to one a minute per channel, so these can't pile up.
	go func() {
		err := c.deliver(s)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.waiting--
		if err != nil && c.ctx.Err() == nil {
			c.notes = append(c.notes, fmt.Sprintf("Gave up sending a spike on %s to the clipper: %v", s.Channel, err))
		}
	}()
}

func (c *ClipSender) deliver(s Spike) error {
	req := &clipperpb.CreateClipRequest{
		ChannelLogin: s.Channel,
		ChannelId:    s.ChannelID,
		SpikeAt:      timestamppb.New(s.At),
		Score:        s.Score,
		Rate:         s.Rate,
		Normal:       s.Normal,
		Chatters:     int32(s.Chatters),
		TopWord:      s.TopWord,
		TopCount:     int32(s.TopCount),
		DetectedAt:   timestamppb.New(s.FoundAt),
	}
	if !s.Trigger.ReceivedAt.IsZero() {
		req.ChatSentAt = timestamppb.New(s.Trigger.SentAt)
		req.ChatReceivedAt = timestamppb.New(s.Trigger.ReceivedAt)
	}
	backoff := clipMinBackoff
	for {
		ctx, cancel := context.WithTimeout(c.ctx, clipTimeout)
		_, err := c.clipper.CreateClip(ctx, req)
		cancel()
		if err == nil {
			c.setDown(false)
			return nil
		}
		var te twirp.Error
		if errors.As(err, &te) && te.Code() == twirp.InvalidArgument || time.Since(s.FoundAt) > clipGiveUp {
			return err
		}
		if c.ctx.Err() != nil {
			return c.ctx.Err()
		}
		c.setDown(true)
		select {
		case <-c.ctx.Done():
			return c.ctx.Err()
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, clipMaxBackoff)
	}
}

func (c *ClipSender) setDown(down bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if down && !c.down {
		c.notes = append(c.notes, "Can't reach the clipper, so no clip yet. Retrying (start it with: go run ./cmd/clipper).")
	} else if !down && c.down {
		c.notes = append(c.notes, fmt.Sprintf("Clipper is back, delivering %d waiting spike(s).", c.waiting))
	}
	c.down = down
}

// Notes returns what happened since the last call, for display.
func (c *ClipSender) Notes() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	notes := c.notes
	c.notes = nil
	return notes
}
