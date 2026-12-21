package score

import "context"

// Bucket is one second of a channel's chat.
type Bucket struct {
	Messages int
	Emotes   int // messages containing at least one emote
}

// Store keeps per-second counters. Times are Unix seconds and ranges are [from, to).
type Store interface {
	Add(ctx context.Context, channel string, sec int64, userID string, hasEmote bool) error
	// Buckets returns one entry per second in the range, zero where nothing was said.
	Buckets(ctx context.Context, channel string, from, to int64) ([]Bucket, error)
	// Chatters counts distinct users across the whole range.
	Chatters(ctx context.Context, channel string, from, to int64) (int, error)
}

// MemoryStore is a ring of recent seconds per channel. Not safe for concurrent use.
type MemoryStore struct {
	size  int64
	rings map[string][]slot
}

type slot struct {
	sec int64
	Bucket
	users map[string]struct{}
}

// NewMemoryStore keeps at least the given number of seconds.
func NewMemoryStore(seconds int) *MemoryStore {
	// The slack covers the second still being filled and a slightly late reader.
	return &MemoryStore{size: int64(seconds) + 10, rings: map[string][]slot{}}
}

func (s *MemoryStore) Add(_ context.Context, channel string, sec int64, userID string, hasEmote bool) error {
	ring := s.rings[channel]
	if ring == nil {
		ring = make([]slot, s.size)
		s.rings[channel] = ring
	}
	b := &ring[sec%s.size]
	if b.sec > sec {
		return nil // older than the ring remembers
	}
	if b.sec != sec || b.users == nil {
		*b = slot{sec: sec, users: map[string]struct{}{}}
	}
	b.Messages++
	if hasEmote {
		b.Emotes++
	}
	b.users[userID] = struct{}{}
	return nil
}

func (s *MemoryStore) Buckets(_ context.Context, channel string, from, to int64) ([]Bucket, error) {
	out := make([]Bucket, to-from)
	if ring := s.rings[channel]; ring != nil {
		for sec := from; sec < to; sec++ {
			if b := &ring[sec%s.size]; b.sec == sec {
				out[sec-from] = b.Bucket
			}
		}
	}
	return out, nil
}

func (s *MemoryStore) Chatters(_ context.Context, channel string, from, to int64) (int, error) {
	seen := map[string]struct{}{}
	if ring := s.rings[channel]; ring != nil {
		for sec := from; sec < to; sec++ {
			if b := &ring[sec%s.size]; b.sec == sec {
				for u := range b.users {
					seen[u] = struct{}{}
				}
			}
		}
	}
	return len(seen), nil
}
