package score

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	// A message can reach Add shortly after its second was committed. Totals are kept this long so
	// the second can be rewritten correctly.
	lateGrace = 10
	// Spare lifetime on every key, so nothing expires while it can still be read.
	expirySlack = 120
)

// RedisStore keeps counters in Redis, so scoring resumes where it stopped after a restart.
//
//	hype:{channel}:counts:<minute>    hash, one field per second: "<messages> <emotes>"
//	hype:{channel}:chatters:<second>  HyperLogLog of user IDs
//	hype:{channel}:state              hash of State
//
// Messages are totalled in the process and written once per Commit. Writes set absolute totals
// instead of incrementing, so repeating one after a timeout can't count a message twice. This
// requires a single writer per channel.
type RedisStore struct {
	rdb   *redis.Client
	keep  int64
	chans map[string]*pendingChannel
}

type pendingChannel struct {
	seconds map[int64]*pendingSecond
	floor   int64 // seconds before this are final
}

type pendingSecond struct {
	messages, emotes int
	users            map[string]struct{}
	known, dirty     bool
}

// NewRedisStore keeps at least the given number of seconds.
func NewRedisStore(rdb *redis.Client, seconds int) *RedisStore {
	return &RedisStore{rdb: rdb, keep: int64(seconds), chans: map[string]*pendingChannel{}}
}

func (s *RedisStore) second(channel string, sec int64) *pendingSecond {
	ch := s.chans[channel]
	if ch == nil {
		ch = &pendingChannel{seconds: map[int64]*pendingSecond{}}
		s.chans[channel] = ch
	}
	if sec < ch.floor {
		return nil
	}
	p := ch.seconds[sec]
	if p == nil {
		p = &pendingSecond{users: map[string]struct{}{}}
		ch.seconds[sec] = p
	}
	return p
}

func (s *RedisStore) Add(channel string, sec int64, userID string, hasEmote bool) {
	p := s.second(channel, sec)
	if p == nil {
		return
	}
	p.messages++
	if hasEmote {
		p.emotes++
	}
	p.users[userID] = struct{}{}
	p.dirty = true
}

func (s *RedisStore) Commit(ctx context.Context, spans []Span) error {
	for _, sp := range spans {
		for sec := sp.From; sec < sp.To; sec++ {
			if p := s.second(sp.Channel, sec); p != nil && !p.known {
				p.known, p.dirty = true, true
			}
		}
		// Bounds memory during a long outage: older seconds would no longer be read anyway.
		s.chans[sp.Channel].trim(sp.To - s.keep)
	}

	ttl := time.Duration(s.keep+expirySlack) * time.Second
	var written []*pendingSecond
	pipe := s.rdb.Pipeline()
	for channel, ch := range s.chans {
		for sec, p := range ch.seconds {
			if !p.known || !p.dirty {
				continue
			}
			key := countsKey(channel, sec/60)
			pipe.HSet(ctx, key, sec, fmt.Sprintf("%d %d", p.messages, p.emotes))
			pipe.Expire(ctx, key, ttl)
			if len(p.users) > 0 {
				users := make([]any, 0, len(p.users))
				for u := range p.users {
					users = append(users, u)
				}
				pipe.PFAdd(ctx, chattersKey(channel, sec), users...)
				pipe.Expire(ctx, chattersKey(channel, sec), ttl)
			}
			written = append(written, p)
		}
	}
	if len(written) > 0 {
		if _, err := pipe.Exec(ctx); err != nil {
			return fmt.Errorf("write counts to redis: %w", err)
		}
	}
	for _, p := range written {
		p.dirty = false
	}
	for _, sp := range spans {
		s.chans[sp.Channel].trim(sp.To - lateGrace)
	}
	return nil
}

func (c *pendingChannel) trim(before int64) {
	c.floor = max(c.floor, before)
	for sec := range c.seconds {
		if sec < c.floor {
			delete(c.seconds, sec)
		}
	}
}

func (s *RedisStore) Read(ctx context.Context, queries []Query) ([]Window, error) {
	if len(queries) == 0 {
		return nil, nil
	}
	pipe := s.rdb.Pipeline()
	counts := make([][]*redis.MapStringStringCmd, len(queries))
	chatters := make([]*redis.IntCmd, len(queries))
	for i, q := range queries {
		for minute := q.From / 60; minute <= (q.To-1)/60; minute++ {
			counts[i] = append(counts[i], pipe.HGetAll(ctx, countsKey(q.Channel, minute)))
		}
		var keys []string
		for sec := q.Split; sec < q.To; sec++ {
			keys = append(keys, chattersKey(q.Channel, sec))
		}
		chatters[i] = pipe.PFCount(ctx, keys...)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, fmt.Errorf("read counts from redis: %w", err)
	}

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
	}
	return out, nil
}

func (s *RedisStore) SaveStates(ctx context.Context, states map[string]State) error {
	if len(states) == 0 {
		return nil
	}
	pipe := s.rdb.Pipeline()
	for channel, st := range states {
		pipe.HSet(ctx, stateKey(channel), st)
		pipe.Expire(ctx, stateKey(channel), time.Duration(s.keep+expirySlack)*time.Second)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("save state to redis: %w", err)
	}
	return nil
}

func (s *RedisStore) LoadStates(ctx context.Context, channels []string) (map[string]State, error) {
	out := map[string]State{}
	if len(channels) == 0 {
		return out, nil
	}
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
