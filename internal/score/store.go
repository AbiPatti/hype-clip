package score

import (
	"context"

	"github.com/AbiPatti/hype-clip/internal/chat"
)

// Bucket is one second of a channel's chat.
type Bucket struct {
	Messages int
	Emotes   int  // messages containing at least one emote
	Known    bool // false if nobody was counting, which is not the same as zero messages
}

// Tally is one channel's total for a second.
type Tally struct {
	Messages int
	Emotes   int
	Users    map[string]struct{}
}

func (t *Tally) add(m chat.Message) {
	t.Messages++
	if len(m.Emotes) > 0 {
		t.Emotes++
	}
	t.Users[m.UserID] = struct{}{}
}

// Query asks for the counts in [From, To) and the distinct chatters in [Split, To), in Unix seconds.
type Query struct {
	Channel         string
	From, Split, To int64
}

type Window struct {
	Buckets  []Bucket // one per second
	Chatters int
}

// State is what must be remembered about a channel besides its counts.
type State struct {
	First     int64 `redis:"first"` // first and latest second with a message since the last break
	Last      int64 `redis:"last"`
	Next      int64 `redis:"next"`  // seconds before this are already counted
	Held      int   `redis:"held"`  // consecutive seconds above the threshold
	Fired     bool  `redis:"fired"` // already reported the burst in progress
	LastSpike int64 `redis:"last_spike"`
}

// Store keeps per-second counters and channel state. Not safe for concurrent use.
type Store interface {
	// Write sets the totals of one second, replacing any written before.
	Write(ctx context.Context, sec int64, tallies map[string]*Tally) error
	// Read answers the queries in order.
	Read(ctx context.Context, queries []Query) ([]Window, error)
	SaveStates(ctx context.Context, states map[string]State) error
	// LoadStates leaves out channels it knows nothing about.
	LoadStates(ctx context.Context, channels []string) (map[string]State, error)
}

// MemoryStore is a ring of recent seconds per channel. Its contents are lost with the process.
type MemoryStore struct {
	size   int64
	rings  map[string][]slot
	states map[string]State
}

type slot struct {
	sec int64
	Tally
}

// NewMemoryStore keeps the given number of seconds.
func NewMemoryStore(seconds int) *MemoryStore {
	return &MemoryStore{size: int64(seconds), rings: map[string][]slot{}, states: map[string]State{}}
}

func (s *MemoryStore) Write(_ context.Context, sec int64, tallies map[string]*Tally) error {
	for channel, t := range tallies {
		if s.rings[channel] == nil {
			s.rings[channel] = make([]slot, s.size)
		}
		s.rings[channel][sec%s.size] = slot{sec: sec, Tally: *t}
	}
	return nil
}

func (s *MemoryStore) Read(_ context.Context, queries []Query) ([]Window, error) {
	out := make([]Window, len(queries))
	for i, q := range queries {
		out[i].Buckets = make([]Bucket, q.To-q.From)
		ring := s.rings[q.Channel]
		if ring == nil {
			continue
		}
		seen := map[string]struct{}{}
		for sec := q.From; sec < q.To; sec++ {
			b := &ring[sec%s.size]
			if b.sec != sec {
				continue
			}
			out[i].Buckets[sec-q.From] = Bucket{Messages: b.Messages, Emotes: b.Emotes, Known: true}
			if sec >= q.Split {
				for u := range b.Users {
					seen[u] = struct{}{}
				}
			}
		}
		out[i].Chatters = len(seen)
	}
	return out, nil
}

func (s *MemoryStore) SaveStates(_ context.Context, states map[string]State) error {
	for ch, st := range states {
		s.states[ch] = st
	}
	return nil
}

func (s *MemoryStore) LoadStates(_ context.Context, channels []string) (map[string]State, error) {
	out := map[string]State{}
	for _, ch := range channels {
		if st, ok := s.states[ch]; ok {
			out[ch] = st
		}
	}
	return out, nil
}
