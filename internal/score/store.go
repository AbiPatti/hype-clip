package score

import "context"

// Bucket is one second of a channel's chat.
type Bucket struct {
	Messages int
	Emotes   int  // messages containing at least one emote
	Known    bool // false if nobody was counting, which is not the same as zero messages
}

// Span is the seconds [From, To) of one channel. All times are Unix seconds.
type Span struct {
	Channel  string
	From, To int64
}

// Query asks for the counts in [From, To) and the distinct chatters in [Split, To).
type Query struct {
	Span
	Split int64
}

type Window struct {
	Buckets  []Bucket // one per second
	Chatters int
}

// State is what the engine must remember about a channel besides its counts.
type State struct {
	First     int64 `redis:"first"` // first and latest message since the last break
	Last      int64 `redis:"last"`
	LastSpike int64 `redis:"last_spike"`
}

// Store keeps per-second counters and channel state. Not safe for concurrent use.
type Store interface {
	// Add counts one message locally. It becomes visible once Commit covers its second.
	Add(channel string, sec int64, userID string, hasEmote bool)
	// Commit declares that every second in the spans was fully watched. After an error the counts
	// are kept and written by a later Commit.
	Commit(ctx context.Context, spans []Span) error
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
	Bucket
	users map[string]struct{}
}

// NewMemoryStore keeps at least the given number of seconds.
func NewMemoryStore(seconds int) *MemoryStore {
	// The slack covers the second still being filled and a slightly late reader.
	return &MemoryStore{size: int64(seconds) + 10, rings: map[string][]slot{}, states: map[string]State{}}
}

// at returns the slot for a second, or nil if it is older than the ring remembers.
func (s *MemoryStore) at(channel string, sec int64) *slot {
	ring := s.rings[channel]
	if ring == nil {
		ring = make([]slot, s.size)
		s.rings[channel] = ring
	}
	b := &ring[sec%s.size]
	if b.sec > sec {
		return nil
	}
	if b.sec != sec {
		*b = slot{sec: sec, users: map[string]struct{}{}}
	}
	return b
}

func (s *MemoryStore) Add(channel string, sec int64, userID string, hasEmote bool) {
	b := s.at(channel, sec)
	if b == nil {
		return
	}
	b.Messages++
	if hasEmote {
		b.Emotes++
	}
	b.users[userID] = struct{}{}
}

func (s *MemoryStore) Commit(_ context.Context, spans []Span) error {
	for _, sp := range spans {
		for sec := sp.From; sec < sp.To; sec++ {
			if b := s.at(sp.Channel, sec); b != nil {
				b.Known = true
			}
		}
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
			if b.sec != sec || !b.Known {
				continue
			}
			out[i].Buckets[sec-q.From] = b.Bucket
			if sec >= q.Split {
				for u := range b.users {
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
