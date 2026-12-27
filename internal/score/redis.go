package score

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/AbiPatti/hype-clip/internal/metrics"
)

// expirySlack is spare lifetime on every key, so nothing expires while it can still be read.
const expirySlack = 120

// RedisStore keeps counters in Redis, so scoring resumes where it stopped after a restart.
//
//	hype:{channel}:counts:<minute>    hash, one field per second: "<messages> <emotes>"
//	hype:{channel}:chatters:<second>  HyperLogLog of user IDs
//	hype:{channel}:state              hash of State
//
// Writes set totals instead of incrementing, so repeating one after a timeout can't count a message
// twice. This requires a single writer per channel, which also makes it safe to keep a copy of the
// counts here. Redis is only asked for those this process didn't write.
type RedisStore struct {
	rdb  *redis.Client
	ttl  time.Duration
	size int64
	seen map[string]*history
}

// history is what is known about a channel's seconds in [from, to), of which it holds the latest.
type history struct {
	from, to int64
	ring     []Bucket
}

func (h *history) covers(q Query) bool {
	return h != nil && q.From >= max(h.from, h.to-int64(len(h.ring))) && q.To <= h.to
}

func (h *history) at(sec int64) *Bucket { return &h.ring[sec%int64(len(h.ring))] }

func (h *history) add(sec int64, b Bucket) {
	// Nobody was counting in between.
	for ; h.to < sec; h.to++ {
		*h.at(h.to) = Bucket{}
	}
	h.to = max(h.to, sec+1)
	*h.at(sec) = b
}

// NewRedisStore keeps at least the given number of seconds.
func NewRedisStore(rdb *redis.Client, seconds int) *RedisStore {
	return &RedisStore{rdb: rdb, ttl: time.Duration(seconds+expirySlack) * time.Second, size: int64(seconds), seen: map[string]*history{}}
}

// Count sends the write and the read together, because under load most of the time went on waiting for
// round trips. Redis runs a connection's commands in order, so the read sees the write.
func (s *RedisStore) Count(ctx context.Context, sec int64, tallies map[string]*Tally, queries []Query) ([]Window, error) {
	pipe := s.rdb.Pipeline()
	s.queueWrite(ctx, pipe, sec, tallies)
	finish := s.queueRead(ctx, pipe, queries)
	start := time.Now()
	_, err := pipe.Exec(ctx)
	metrics.Redis("count", start)
	if err != nil {
		return nil, fmt.Errorf("count in redis: %w", err)
	}
	return finish()
}

// Write sets the totals of one second without reading anything back.
func (s *RedisStore) Write(ctx context.Context, sec int64, tallies map[string]*Tally) error {
	pipe := s.rdb.Pipeline()
	s.queueWrite(ctx, pipe, sec, tallies)
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("write counts to redis: %w", err)
	}
	return nil
}

// Read answers the queries in order.
func (s *RedisStore) Read(ctx context.Context, queries []Query) ([]Window, error) {
	pipe := s.rdb.Pipeline()
	finish := s.queueRead(ctx, pipe, queries)
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, fmt.Errorf("read counts from redis: %w", err)
	}
	return finish()
}

func (s *RedisStore) queueWrite(ctx context.Context, pipe redis.Pipeliner, sec int64, tallies map[string]*Tally) {
	for channel, t := range tallies {
		key := countsKey(channel, sec/60)
		pipe.HSet(ctx, key, sec, fmt.Sprintf("%d %d", t.Messages, t.Emotes))
		pipe.Expire(ctx, key, s.ttl)
		if len(t.Users) > 0 {
			users := make([]any, 0, len(t.Users))
			for u := range t.Users {
				users = append(users, u)
			}
			pipe.PFAdd(ctx, chattersKey(channel, sec), users...)
			pipe.Expire(ctx, chattersKey(channel, sec), s.ttl)
		}
		// Right even if the write fails: these messages were seen, and a retry sets the same total.
		if h := s.seen[channel]; h != nil {
			h.add(sec, Bucket{Messages: t.Messages, Emotes: t.Emotes, Known: true})
		}
	}
}

// queueRead returns the function that makes sense of the replies once the pipeline has run.
func (s *RedisStore) queueRead(ctx context.Context, pipe redis.Pipeliner, queries []Query) func() ([]Window, error) {
	counts := make([][]*redis.MapStringStringCmd, len(queries))
	chatters := make([]*redis.IntCmd, len(queries))
	for i, q := range queries {
		for minute := q.From / 60; minute <= (q.To-1)/60 && !s.seen[q.Channel].covers(q); minute++ {
			counts[i] = append(counts[i], pipe.HGetAll(ctx, countsKey(q.Channel, minute)))
		}
		var keys []string
		for sec := q.Split; sec < q.To; sec++ {
			keys = append(keys, chattersKey(q.Channel, sec))
		}
		chatters[i] = pipe.PFCount(ctx, keys...)
	}
	return func() ([]Window, error) { return s.windows(queries, counts, chatters) }
}

func (s *RedisStore) windows(queries []Query, counts [][]*redis.MapStringStringCmd, chatters []*redis.IntCmd) ([]Window, error) {
	out := make([]Window, len(queries))
	for i, q := range queries {
		out[i] = Window{Buckets: make([]Bucket, q.To-q.From), Chatters: int(chatters[i].Val())}
		for _, cmd := range counts[i] {
			for field, value := range cmd.Val() {
				sec, err := strconv.ParseInt(field, 10, 64)
				if err != nil {
					return nil, fmt.Errorf("bad second %q in redis: %w", field, err)
				}
				if sec < q.From || sec >= q.To {
					continue
				}
				b := Bucket{Known: true}
				if _, err := fmt.Sscanf(value, "%d %d", &b.Messages, &b.Emotes); err != nil {
					return nil, fmt.Errorf("bad count %q in redis: %w", value, err)
				}
				out[i].Buckets[sec-q.From] = b
			}
		}
		if counts[i] == nil {
			for sec := q.From; sec < q.To; sec++ {
				out[i].Buckets[sec-q.From] = *s.seen[q.Channel].at(sec)
			}
		} else if q.To-q.From <= s.size {
			h := &history{from: q.From, to: q.To, ring: make([]Bucket, s.size)}
			for sec := q.From; sec < q.To; sec++ {
				*h.at(sec) = out[i].Buckets[sec-q.From]
			}
			s.seen[q.Channel] = h
		}
	}
	return out, nil
}

func (s *RedisStore) SaveStates(ctx context.Context, states map[string]State) error {
	pipe := s.rdb.Pipeline()
	for channel, st := range states {
		pipe.HSet(ctx, stateKey(channel), st)
		pipe.Expire(ctx, stateKey(channel), s.ttl)
	}
	defer metrics.Redis("save", time.Now())
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("save state to redis: %w", err)
	}
	return nil
}

func (s *RedisStore) LoadStates(ctx context.Context, channels []string) (map[string]State, error) {
	out := map[string]State{}
	pipe := s.rdb.Pipeline()
	cmds := make([]*redis.MapStringStringCmd, len(channels))
	for i, channel := range channels {
		cmds[i] = pipe.HGetAll(ctx, stateKey(channel))
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, fmt.Errorf("load state from redis: %w", err)
	}
	for i, cmd := range cmds {
		if len(cmd.Val()) == 0 {
			continue
		}
		var st State
		if err := cmd.Scan(&st); err != nil {
			return nil, fmt.Errorf("bad state for %s in redis: %w", channels[i], err)
		}
		out[channels[i]] = st
	}
	return out, nil
}

// The braces keep a channel's keys on one node if Redis is ever run as a cluster, which PFCOUNT over
// several keys requires.
func countsKey(channel string, minute int64) string {
	return fmt.Sprintf("hype:{%s}:counts:%d", channel, minute)
}

func chattersKey(channel string, sec int64) string {
	return fmt.Sprintf("hype:{%s}:chatters:%d", channel, sec)
}

func stateKey(channel string) string { return fmt.Sprintf("hype:{%s}:state", channel) }
