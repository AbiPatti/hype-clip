// Package ingest groups live chat into whole seconds and delivers them to the hype service,
// holding on to them while that service is unavailable.
package ingest

import (
	"math"
	"sync"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
	"github.com/AbiPatti/hype-clip/internal/metrics"
	"github.com/AbiPatti/hype-clip/internal/score"
)

const (
	// Scoring looks back just over 5 minutes, so holding more would be wasted.
	maxSeconds = 360
	// Bounds memory when chat is extremely busy.
	maxMessages = 300_000
	// Seconds are closed as they end. If this many end at once the process was asleep, not watching.
	maxStall = 5

	never = math.MaxInt64
)

// Buffer is a queue of finished seconds. When full it drops the oldest: recent chat is what rebuilds
// the baseline. Safe for concurrent use.
type Buffer struct {
	channels []string
	ready    chan struct{} // signalled when a second is queued

	mu       sync.Mutex
	open     int64 // the earliest second not closed yet
	pending  map[int64][]chat.Message
	watching int64 // first second watched from start to end; never while disconnected
	queue    []score.Second
	messages int
	dropped  int
}

func NewBuffer(channels []string, now time.Time) *Buffer {
	return &Buffer{
		channels: channels,
		ready:    make(chan struct{}, 1),
		open:     now.Unix(),
		pending:  map[int64][]chat.Message{},
		watching: never,
	}
}

// SetChannels changes the channels of seconds from here on. Call it while disconnected.
func (b *Buffer) SetChannels(channels []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.channels = channels
}

// Add files a message under the second it was received. One that arrives just after its second
// closed goes into the next, rather than being lost.
func (b *Buffer) Add(m chat.Message) {
	b.mu.Lock()
	defer b.mu.Unlock()
	sec := max(m.ReceivedAt.Unix(), b.open)
	b.pending[sec] = append(b.pending[sec], m)
}

// SetConnected records when chat starts and stops flowing. Seconds only partly watched are left out,
// since their counts would be too low.
func (b *Buffer) SetConnected(up bool, now time.Time) {
	b.Close(now)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.watching = never
	if up {
		b.watching = now.Unix() + 1
	}
}

// Close queues every second that has ended by now.
func (b *Buffer) Close(now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	end := now.Unix()
	if end-b.open > maxStall && b.watching != never {
		b.watching = max(b.watching, end+1)
	}
	for ; b.open < end; b.open++ {
		msgs := b.pending[b.open]
		delete(b.pending, b.open)
		if b.open < b.watching {
			continue
		}
		b.queue = append(b.queue, score.Second{Unix: b.open, Channels: b.channels, Messages: msgs})
		b.messages += len(msgs)
	}
	for len(b.queue) > maxSeconds || b.messages > maxMessages && len(b.queue) > 1 {
		metrics.Dropped.Add(float64(len(b.queue[0].Messages)))
		b.dropFirst()
		b.dropped++
	}
	if len(b.queue) > 0 {
		b.wake()
	}
}

func (b *Buffer) wake() {
	select {
	case b.ready <- struct{}{}:
	default:
	}
}

func (b *Buffer) dropFirst() {
	b.messages -= len(b.queue[0].Messages)
	b.queue[0] = score.Second{} // release the messages before the slice moves on
	b.queue = b.queue[1:]
}

// Peek returns the oldest seconds without removing them: at least one if there are any, then as
// many as fit in the limits.
func (b *Buffer) Peek(seconds, messages int) []score.Second {
	b.mu.Lock()
	defer b.mu.Unlock()
	n, total := 0, 0
	for n < len(b.queue) && n < seconds {
		total += len(b.queue[n].Messages)
		if n > 0 && total > messages {
			break
		}
		n++
	}
	return append([]score.Second(nil), b.queue[:n]...)
}

// Done removes everything up to and including a second.
func (b *Buffer) Done(through int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for len(b.queue) > 0 && b.queue[0].Unix <= through {
		b.dropFirst()
	}
}

// Held returns how many seconds are waiting, and how many have been dropped since the last call.
func (b *Buffer) Held() (waiting, dropped int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	waiting, dropped = len(b.queue), b.dropped
	b.dropped = 0
	return waiting, dropped
}
