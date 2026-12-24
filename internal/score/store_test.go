package score

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

var ctx = context.Background()

// eachStore runs a test on every Store. open returns a new store over the same data, as a restarted
// process would get. Set REDIS_TEST_ADDR to include a real Redis; its database 15 is erased.
func eachStore(t *testing.T, test func(t *testing.T, open func() Store)) {
	seconds := DefaultConfig().History()
	t.Run("memory", func(t *testing.T) {
		s := NewMemoryStore(seconds)
		test(t, func() Store { return s })
	})
	t.Run("miniredis", func(t *testing.T) {
		onRedis(t, &redis.Options{Addr: miniredis.RunT(t).Addr()}, seconds, test)
	})
	if addr := os.Getenv("REDIS_TEST_ADDR"); addr != "" {
		t.Run("redis", func(t *testing.T) {
			onRedis(t, &redis.Options{Addr: addr, DB: 15}, seconds, test)
		})
	}
}

func onRedis(t *testing.T, opt *redis.Options, seconds int, test func(*testing.T, func() Store)) {
	rdb := redis.NewClient(opt)
	t.Cleanup(func() { rdb.Close() })
	if err := rdb.FlushDB(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	test(t, func() Store { return NewRedisStore(rdb, seconds) })
}

func (s *sim) restart(store Store, downFor int64) (resumed int) {
	s.t.Helper()
	s.now += downFor
	s.e = NewEngine(DefaultConfig(), store)
	names, err := s.e.Restore(ctx, []string{"c", "never-seen"}, time.Unix(s.now, 0))
	if err != nil {
		s.t.Fatal(err)
	}
	return len(names)
}

func TestStoreCounts(t *testing.T) {
	eachStore(t, func(t *testing.T, open func() Store) {
		const at = 1_800_000_058 // the range crosses a minute, so it spans two Redis keys
		s := open()
		s.Add("a", at, "u1", true)
		s.Add("a", at, "u1", false)
		s.Add("a", at+2, "u2", false)
		s.Add("a", at+4, "u3", false) // not committed
		s.Add("b", at, "u9", false)
		if err := s.Commit(ctx, []Span{{"a", at, at + 4}}); err != nil {
			t.Fatal(err)
		}
		s.Add("a", at+2, "u4", false) // late, picked up by the next commit
		if err := s.Commit(ctx, []Span{{"a", at + 3, at + 4}}); err != nil {
			t.Fatal(err)
		}

		w, err := open().Read(ctx, []Query{{Span{"a", at - 1, at + 5}, at + 1}, {Span{"b", at, at + 1}, at}})
		if err != nil {
			t.Fatal(err)
		}
		want := []Bucket{{}, {2, 1, true}, {0, 0, true}, {2, 0, true}, {0, 0, true}, {}}
		for i, b := range w[0].Buckets {
			if b != want[i] {
				t.Errorf("second %d: got %+v, want %+v", i, b, want[i])
			}
		}
		if w[0].Chatters != 2 {
			t.Errorf("got %d chatters, want 2", w[0].Chatters)
		}
		if w[1].Buckets[0].Known {
			t.Error("uncommitted channel should be unknown")
		}
	})
}

func TestBurstOnEveryStore(t *testing.T) {
	eachStore(t, func(t *testing.T, open func() Store) {
		s := newSimOn(t, open())
		s.run(300, 2, 1000, nil)
		s.want(0)
		s.run(20, 20, 1000, nil)
		s.want(1)
	})
}

func TestRestartKeepsBaseline(t *testing.T) {
	for _, down := range []int64{0, 1, 30, 55} {
		eachStore(t, func(t *testing.T, open func() Store) {
			s := newSimOn(t, open())
			s.run(300, 10, 1000, nil)
			if n := s.restart(open(), down); n != 1 {
				t.Fatalf("resumed %d channels, want 1", n)
			}
			// Ordinary chat must not look like a burst just because nobody counted for a while.
			s.run(8, 10, 1000, nil)
			s.want(0)
			if !s.last.Ready || s.last.Normal != 10 {
				t.Fatalf("down %ds: want ready with normal 10, got %+v", down, s.last)
			}
			s.run(5, 60, 1000, nil)
			s.want(1)
		})
	}
}

func TestRestartKeepsCooldown(t *testing.T) {
	eachStore(t, func(t *testing.T, open func() Store) {
		s := newSimOn(t, open())
		s.run(300, 2, 1000, nil)
		s.run(5, 20, 1000, nil)
		s.want(1)
		s.restart(open(), 5)
		s.run(8, 2, 1000, nil)
		s.run(5, 60, 1000, nil)
		s.want(1)
	})
}

func TestLongDowntimeStartsOver(t *testing.T) {
	eachStore(t, func(t *testing.T, open func() Store) {
		s := newSimOn(t, open())
		s.run(300, 2, 1000, nil)
		if n := s.restart(open(), 120); n != 0 {
			t.Fatalf("resumed %d channels, want 0", n)
		}
		s.run(50, 20, 1000, nil)
		s.want(0)
	})
}

func TestStalledProcessIsNotSilence(t *testing.T) {
	s := newSim(t)
	s.run(300, 10, 1000, nil)
	s.now += 40
	s.run(10, 10, 1000, nil)
	s.want(0)
	if s.last.Normal != 10 {
		t.Errorf("normal %.2f, want 10", s.last.Normal)
	}
}

func TestRedisOutage(t *testing.T) {
	for _, loseData := range []bool{false, true} {
		mr := miniredis.RunT(t)
		rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		defer rdb.Close()
		s := newSimOn(t, NewRedisStore(rdb, DefaultConfig().History()))
		s.run(300, 10, 1000, nil)

		mr.SetError("down")
		for range 20 {
			for i := range 10 {
				s.e.store.Add("c", s.now, string(rune('a'+i)), false)
			}
			s.now++
			if _, err := s.e.Tick(ctx, time.Unix(s.now, 0)); err == nil {
				t.Fatal("want an error while redis is down")
			}
		}
		mr.SetError("")
		if loseData {
			mr.FlushAll()
		}

		s.run(10, 10, 1000, nil)
		s.want(0)
		if s.last.Normal != 10 {
			t.Errorf("loseData=%v: normal %.2f, want 10", loseData, s.last.Normal)
		}
		if s.last.Ready == loseData {
			t.Errorf("loseData=%v: ready=%v", loseData, s.last.Ready)
		}
	}
}

func TestRedisKeysExpire(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()
	s := newSimOn(t, NewRedisStore(rdb, DefaultConfig().History()))
	s.run(5, 3, 1000, nil)
	if len(mr.Keys()) == 0 {
		t.Fatal("nothing stored")
	}
	mr.FastForward(10 * time.Minute)
	if keys := mr.Keys(); len(keys) != 0 {
		t.Errorf("keys left behind: %v", keys)
	}
}
