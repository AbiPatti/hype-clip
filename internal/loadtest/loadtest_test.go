package loadtest

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"google.golang.org/protobuf/proto"

	"github.com/AbiPatti/hype-clip/internal/hype"
	"github.com/AbiPatti/hype-clip/internal/score"
	"github.com/AbiPatti/hype-clip/rpc/hypepb"
)

// target is a hype service that can be made to freeze, or to lose what it confirms.
func target(t *testing.T, wrap func(http.Handler) http.Handler) (string, *redis.Client) {
	rdb := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	t.Cleanup(func() { rdb.Close() })
	cfg := score.DefaultConfig()
	h := hypepb.NewHypeServiceServer(hype.NewServer(hype.NewScorer(cfg, score.NewRedisStore(rdb, cfg.History()))))
	srv := httptest.NewServer(wrap(h))
	t.Cleanup(srv.Close)
	return srv.URL, rdb
}

func load(url string) Config {
	return Config{HypeURL: url, Rate: 12_000, Channels: 6, Ingests: 2, Warmup: time.Second, For: 4 * time.Second,
		Samples: MadeUp(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func TestCountsEveryMessage(t *testing.T) {
	t.Parallel()
	url, rdb := target(t, func(h http.Handler) http.Handler { return h })
	r, err := Run(context.Background(), load(url), rdb)
	if err != nil {
		t.Fatal(err)
	}
	if r.Sent != 1000 || r.Lost() != 0 || r.Undelivered != 0 || len(r.Seconds) != 8 || r.Expected != 8 {
		t.Errorf("got %+v", r)
	}
}

// A frozen service must make every second that was due meanwhile look slow, not only the one call
// that was in progress.
func TestFreezeCountsAgainstEverySecond(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	url, rdb := target(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 3 {
				time.Sleep(2500 * time.Millisecond)
			}
			h.ServeHTTP(w, r)
		})
	})
	cfg := load(url)
	cfg.Ingests = 1
	r, err := Run(context.Background(), cfg, rdb)
	if err != nil {
		t.Fatal(err)
	}
	slow := 0
	for _, s := range r.Seconds {
		if s.Latency > 400*time.Millisecond {
			slow++
		}
	}
	if slow != 3 || r.Lost() != 0 {
		t.Errorf("%d slow seconds, want 3; lost %d", slow, r.Lost())
	}
}

func TestNoticesLostMessages(t *testing.T) {
	t.Parallel()
	var calls, swallowed atomic.Int32
	url, rdb := target(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 4 { // says yes without storing anything
				body, _ := io.ReadAll(r.Body)
				var batch hypepb.IngestBatchRequest
				if err := proto.Unmarshal(body, &batch); err != nil {
					t.Error(err)
				}
				for _, s := range batch.Seconds {
					swallowed.Add(int32(len(s.Messages)))
				}
				w.Header().Set("Content-Type", "application/protobuf")
				return
			}
			h.ServeHTTP(w, r)
		})
	})
	r, err := Run(context.Background(), load(url), rdb)
	if err != nil {
		t.Fatal(err)
	}
	if want := int(swallowed.Load()); want == 0 || r.Lost() != want {
		t.Errorf("lost %d, want the %d messages that were thrown away", r.Lost(), want)
	}
}

func TestPercentile(t *testing.T) {
	var v []time.Duration
	for i := 100; i > 0; i-- {
		v = append(v, time.Duration(i))
	}
	for p, want := range map[float64]time.Duration{50: 50, 99: 99, 100: 100} {
		if got := Percentile(v, p); got != want {
			t.Errorf("p%v = %d, want %d", p, got, want)
		}
	}
}
