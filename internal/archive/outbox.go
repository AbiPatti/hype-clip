// Package archive sends finished clips to permanent storage without holding up the clipper.
package archive

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/AbiPatti/hype-clip/internal/clipper"
	"github.com/AbiPatti/hype-clip/internal/history"
)

const (
	sendTimeout = 10 * time.Second
	minBackoff  = time.Second
	maxBackoff  = time.Minute
)

// Outbox sends each clip until it is acknowledged, in order. Acknowledged IDs are kept in a file, so
// after a restart only the rest is sent. Deleting that file sends everything again.
type Outbox struct {
	send func(context.Context, history.Event) error
	log  *slog.Logger

	mu     sync.Mutex
	file   *os.File
	known  map[string]bool // sent or waiting
	queue  []history.Event
	filled chan struct{}
}

func Open(path string, send func(context.Context, history.Event) error, log *slog.Logger) (*Outbox, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	// A crash can cut the last line short. Without this the next ID would be glued to it.
	if len(raw) > 0 && raw[len(raw)-1] != '\n' {
		if _, err := f.WriteString("\n"); err != nil {
			f.Close()
			return nil, err
		}
	}
	o := &Outbox{send: send, log: log, file: f, known: map[string]bool{}, filled: make(chan struct{}, 1)}
	for _, id := range bytes.Fields(raw) {
		o.known[string(id)] = true
	}
	return o, nil
}

// Add queues a ready clip and returns at once. Clips already sent or waiting are ignored.
func (o *Outbox) Add(c clipper.Clip) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.known[c.ID] {
		return
	}
	o.known[c.ID] = true
	o.queue = append(o.queue, event(c))
	select {
	case o.filled <- struct{}{}:
	default:
	}
}

// Run sends queued clips until ctx ends. Whatever is left is offered again on the next start.
func (o *Outbox) Run(ctx context.Context) {
	defer o.file.Close()
	for {
		e, ok := o.next()
		if !ok {
			select {
			case <-ctx.Done():
				return
			case <-o.filled:
				continue
			}
		}
		if !o.deliver(ctx, e) {
			return
		}
	}
}

func (o *Outbox) next() (history.Event, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.queue) == 0 {
		return history.Event{}, false
	}
	return o.queue[0], true
}

// deliver retries even when the answer was lost: storage recognizes a repeated clip by its key.
func (o *Outbox) deliver(ctx context.Context, e history.Event) bool {
	backoff := minBackoff
	for failures := 0; ; failures++ {
		sendCtx, cancel := context.WithTimeout(ctx, sendTimeout)
		err := o.send(sendCtx, e)
		cancel()
		if err == nil {
			o.done(e, failures)
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		// Once per outage, not once per attempt.
		if failures == 0 {
			o.log.Warn("can't save clip history; clips are still made and will be sent later", "id", e.ID, "err", err)
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func (o *Outbox) done(e history.Event, failures int) {
	o.mu.Lock()
	o.queue = o.queue[1:]
	waiting := len(o.queue)
	o.mu.Unlock()
	if _, err := o.file.WriteString(e.ID + "\n"); err != nil {
		o.log.Warn("can't note that a clip was sent; it will be sent again after a restart", "id", e.ID, "err", err)
	}
	o.log.Info("clip history sent", "id", e.ID, "failed_attempts", failures, "waiting", waiting)
}

func event(c clipper.Clip) history.Event {
	return history.Event{
		Version:      history.Version,
		ID:           c.ID,
		Channel:      c.Channel,
		TwitchID:     c.TwitchID,
		Score:        c.Score,
		Rate:         c.Rate,
		Normal:       c.Normal,
		Chatters:     c.Chatters,
		TopWord:      c.TopWord,
		URL:          c.URL,
		EmbedURL:     c.EmbedURL,
		ThumbnailURL: c.ThumbnailURL,
		Duration:     c.Duration,
		SpikeAt:      c.SpikeAt.UTC(),
		CreatedAt:    c.CreatedAt.UTC(),
		ReadyAt:      c.ReadyAt.UTC(),
	}
}
