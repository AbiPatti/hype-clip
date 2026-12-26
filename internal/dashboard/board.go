package dashboard

import (
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/AbiPatti/hype-clip/rpc/dashboardpb"
	"github.com/AbiPatti/hype-clip/rpc/hypepb"
)

const (
	// keep is how many seconds of readings a newly opened page gets.
	keep = 300
	// forget is how long after its last reading a channel is still listed.
	forget = 10 * time.Minute
)

// board remembers recent readings, so a page doesn't open on an empty chart. Safe for concurrent use.
type board struct {
	mu        sync.Mutex
	channels  map[string][]*hypepb.Reading
	threshold float64
}

func newBoard() *board { return &board{channels: map[string][]*hypepb.Reading{}} }

func (b *board) add(r *hypepb.Readings) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.threshold = r.Threshold
	for _, x := range r.Readings {
		name := x.Score.GetChannel()
		past := b.channels[name]
		if n := len(past); n > 0 {
			last := past[n-1]
			if !x.Score.At.AsTime().After(last.Score.At.AsTime()) {
				continue
			}
			// Only the newest words are ever shown. Replaced, not edited: a request may be reading it.
			past[n-1] = &hypepb.Reading{Score: last.Score, Spike: last.Spike}
		}
		past = append(past, x)
		if len(past) > keep {
			past = slices.Clone(past[len(past)-keep:])
		}
		b.channels[name] = past
	}
}

func (b *board) snapshot(now time.Time) *dashboardpb.GetChannelsResponse {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := &dashboardpb.GetChannelsResponse{Threshold: b.threshold}
	for name, past := range b.channels {
		if now.Sub(past[len(past)-1].Score.At.AsTime()) > forget {
			delete(b.channels, name)
			continue
		}
		out.Channels = append(out.Channels, &dashboardpb.Channel{Name: name, History: slices.Clone(past)})
	}
	slices.SortFunc(out.Channels, func(x, y *dashboardpb.Channel) int { return strings.Compare(x.Name, y.Name) })
	return out
}

// only forgets every channel not listed, and reports whether there were any.
func (b *board) only(names []string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	before := len(b.channels)
	maps.DeleteFunc(b.channels, func(name string, _ []*hypepb.Reading) bool { return !slices.Contains(names, name) })
	return len(b.channels) < before
}

func (b *board) reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	clear(b.channels)
}
