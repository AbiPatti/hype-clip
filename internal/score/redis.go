package score

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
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
// twice. This requires a single writer per channel.
type RedisStore struct {
	rdb *redis.Client
	ttl time.Duration
}

// NewRedisStore keeps at least the given number of seconds.
func NewRedisStore(rdb *redis.Client, seconds int) *RedisStore {
	return &RedisStore{rdb: rdb, ttl: time.Duration(seconds+expirySlack) * time.Second}
}

func (s *RedisStore) Write(ctx context.Context, sec int64, tallies map[string]*Tally) error {
	pipe := s.rdb.Pipeline()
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
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("write counts to redis: %w", err)
	}
	return nil
}

func (s *RedisStore) Read(ctx context.Context, queries []Query) ([]Window, error) {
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
	pipe := s.rdb.Pipeline()
	for channel, st := range states {
		pipe.HSet(ctx, stateKey(channel), st)
		pipe.Expire(ctx, stateKey(channel), s.ttl)
	}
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
