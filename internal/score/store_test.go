package score

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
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

func (s *sim) restart(store Store) { s.e = NewEngine(DefaultConfig(), store) }

func tally(messages, emotes int, users ...string) *Tally {
	t := &Tally{Messages: messages, Emotes: emotes, Users: map[string]struct{}{}}
	for _, u := range users {
		t.Users[u] = struct{}{}
	}
	return t
}

func TestStoreCounts(t *testing.T) {
	eachStore(t, func(t *testing.T, open func() Store) {
		const at = 1_800_000_058 // the range crosses a minute, so it spans two Redis keys
		s := open()
		for _, w := range []struct {
			sec int64
			t   *Tally
		}{{at, tally(2, 1, "u1")}, {at + 1, tally(0, 0)}, {at + 2, tally(1, 0, "u2")}, {at + 2, tally(2, 0, "u2", "u4")}} {
			if _, err := s.Count(ctx, w.sec, map[string]*Tally{"a": w.t}, nil); err != nil {
				t.Fatal(err)
			}
		}
		w, err := open().Count(ctx, at, nil, []Query{{"a", at - 1, at + 1, at + 4}, {"b", at, at, at + 1}})
		if err != nil {
			t.Fatal(err)
		}
		want := []Bucket{{}, {2, 1, true}, {0, 0, true}, {2, 0, true}, {}}
		for i, b := range w[0].Buckets {
			if b != want[i] {
				t.Errorf("second %d: got %+v, want %+v", i, b, want[i])
			}
		}
		if w[0].Chatters != 2 {
			t.Errorf("got %d chatters, want 2", w[0].Chatters)
		}
		if w[1].Buckets[0].Known {
			t.Error("channel never written should be unknown")
		}
	})
}

func TestStateRoundTrip(t *testing.T) {
	eachStore(t, func(t *testing.T, open func() Store) {
		want := State{First: 1, Last: 2, Next: 3, Held: 4, Fired: true, LastSpike: 5}
		if err := open().SaveStates(ctx, map[string]State{"a": want}); err != nil {
			t.Fatal(err)
		}
		got, err := open().LoadStates(ctx, []string{"a", "never-seen"})
		if err != nil || len(got) != 1 || got["a"] != want {
			t.Fatalf("got %+v, %v", got, err)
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

func TestUnwatchedSecondsAreNotSilence(t *testing.T) {
	for _, gap := range []int64{0, 1, 30, 55} {
		eachStore(t, func(t *testing.T, open func() Store) {
			s := newSimOn(t, open())
			s.run(300, 10, 1000, nil)
			s.now += gap
			s.restart(open())
			// Ordinary chat must not look like a burst just because nobody counted for a while.
			s.run(8, 10, 1000, nil)
			s.want(0)
			if !s.last.Ready || s.last.Normal != 10 {
				t.Fatalf("gap %ds: want ready with normal 10, got %+v", gap, s.last)
			}
			s.run(5, 60, 1000, nil)
			s.want(1)
		})
	}
}

// With no seconds missing, a restart must not change a single score.
func TestRestartIsInvisible(t *testing.T) {
	eachStore(t, func(t *testing.T, open func() Store) {
		play := func(restarts bool) (scores []float64, spikes []int64) {
			s := newSimOn(t, open())
			for i := range 420 {
				rate := 3
				if i > 200 && i < 290 { // longer than the cooldown, so forgetting Fired would fire twice
					rate = 40 + i
				}
				s.run(1, rate, 1000, nil)
				scores = append(scores, s.last.Score)
				if restarts {
					s.restart(open())
				}
			}
			for _, at := range s.spikes {
				spikes = append(spikes, at-s.now)
			}
			return scores, spikes
		}
		wantScores, wantSpikes := play(false)
		if len(wantSpikes) == 0 {
			t.Fatal("the test chat should spike")
		}
		if err := open().SaveStates(ctx, map[string]State{"c": {}}); err != nil {
			t.Fatal(err)
		}
		scores, spikes := play(true)
		if !slices.Equal(scores, wantScores) || !slices.Equal(spikes, wantSpikes) {
			t.Errorf("restarting changed the result: spikes %v, want %v", spikes, wantSpikes)
		}
	})
}

func TestRepeatedSecondIsIgnored(t *testing.T) {
	eachStore(t, func(t *testing.T, open func() Store) {
		s := newSimOn(t, open())
		s.run(70, 2, 1000, nil)
		for _, restart := range []bool{false, true} {
			if restart {
				s.restart(open())
			}
			msgs := make([]chat.Message, 500)
			for i := range msgs {
				msgs[i] = chat.Message{ChannelLogin: "c", UserID: fmt.Sprint(i)}
			}
			got, err := s.e.Score(ctx, Second{s.now - 1, []string{"c"}, msgs})
			if err != nil || len(got) != 0 {
				t.Fatalf("restart=%v: want nothing, got %+v, %v", restart, got, err)
			}
		}
		s.run(1, 2, 1000, nil)
		if s.last.Rate != 2 {
			t.Errorf("rate %.1f, want 2", s.last.Rate)
		}
	})
}

func TestRestartKeepsCooldown(t *testing.T) {
	eachStore(t, func(t *testing.T, open func() Store) {
		s := newSimOn(t, open())
		s.run(300, 2, 1000, nil)
		s.run(5, 20, 1000, nil)
		s.want(1)
		s.restart(open())
		s.run(13, 2, 1000, nil)
		s.run(5, 60, 1000, nil)
		s.want(1)
	})
}

func TestLongGapStartsOver(t *testing.T) {
	eachStore(t, func(t *testing.T, open func() Store) {
		s := newSimOn(t, open())
		s.run(300, 2, 1000, nil)
		s.now += 120
		s.restart(open())
		s.run(50, 20, 1000, nil)
		s.want(0)
	})
}

// failing makes one kind of Store call fail, after it may already have taken effect.
type failing struct {
	Store
	write, save bool
}

var errDown = errors.New("down")

func (f *failing) Count(ctx context.Context, sec int64, t map[string]*Tally, q []Query) ([]Window, error) {
	if w, err := f.Store.Count(ctx, sec, t, q); err != nil || !f.write {
		return w, err
	}
	return nil, errDown
}

func (f *failing) SaveStates(ctx context.Context, st map[string]State) error {
	if f.save {
		return errDown
	}
	return f.Store.SaveStates(ctx, st)
}

func TestFailedSecondCanBeRetried(t *testing.T) {
	eachStore(t, func(t *testing.T, open func() Store) {
		f := &failing{Store: open()}
		s := newSimOn(t, f)
		s.run(300, 10, 1000, nil)
		msgs := []chat.Message{{ChannelLogin: "c", UserID: "1"}}
		for _, step := range []*bool{&f.write, &f.save} {
			*step = true
			for range 3 {
				if _, err := s.e.Score(ctx, Second{s.now, []string{"c"}, msgs}); !errors.Is(err, errDown) {
					t.Fatalf("got %v", err)
				}
			}
			*step = false
		}
		s.second(msgs)
		if want := (4*10 + 1) / 5.0; s.last.Rate != want {
			t.Errorf("rate %.2f, want %.2f", s.last.Rate, want)
		}
	})
}

// The running process knows what is normal, so only the latest chatters are lost with Redis. They make
// scores too low for a few seconds, never too high.
func TestRedisLosingItsDataIsSurvived(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()
	s := newSimOn(t, NewRedisStore(rdb, DefaultConfig().History()))
	s.run(300, 10, 1000, nil)
	mr.FlushAll()
	s.run(20, 10, 1000, nil)
	s.want(0)
	if !s.last.Ready || s.last.Normal != 10 {
		t.Errorf("want ready with normal 10, got %+v", s.last)
	}
	s.run(5, 60, 1000, nil)
	s.want(1)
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

// Counts this process wrote come from its own copy; those from before it started, from Redis.
func TestStoreAsksRedisOnlyForWhatItDoesNotKnow(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()
	const at = 1_800_000_000
	write := func(s *RedisStore, sec int64, n int) {
		if err := s.Write(ctx, sec, map[string]*Tally{"a": tally(n, 0, "u")}); err != nil {
			t.Fatal(err)
		}
	}
	read := func(s *RedisStore, from, to int64) (out []int) {
		w, err := s.Read(ctx, []Query{{"a", from, to - 1, to}})
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range w[0].Buckets {
			if !b.Known {
				b.Messages = -1
			}
			out = append(out, b.Messages)
		}
		return out
	}
	want := func(got []int, want ...int) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	}

	write(NewRedisStore(rdb, 5), at, 1)
	s := NewRedisStore(rdb, 5)
	write(s, at+1, 2)
	want(read(s, at, at+2), 1, 2)
	mr.FlushAll()
	write(s, at+4, 5) // two seconds nobody counted
	want(read(s, at, at+5), 1, 2, -1, -1, 5)
	write(s, at+4, 6) // a retry replaces the total
	write(s, at+5, 7)
	want(read(s, at+1, at+6), 2, -1, -1, 6, 7)
	want(read(s, at, at+6), -1, -1, -1, -1, 6, 7) // no longer remembered, so Redis is asked
}
