package bus

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/alicebob/miniredis/v2/server"

	"github.com/AbiPatti/hype-clip/rpc/clipperpb"
	"github.com/AbiPatti/hype-clip/rpc/hypepb"
)

func wait[T any](t *testing.T, c <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

func TestDeliversAndRejoinsAfterRedisRestarts(t *testing.T) {
	srv := miniredis.RunT(t)
	joined, clips, readings := make(chan bool, 10), make(chan string, 10), make(chan float64, 10)
	in := Connect(srv.Addr())
	defer in.Close()
	go Listener{
		Readings: func(r *hypepb.Readings) { readings <- r.Threshold },
		Clip:     func(c *clipperpb.Clip) { clips <- c.Id },
		Joined:   func() { joined <- true },
	}.Listen(t.Context(), in)
	wait(t, joined, "first join")

	out := Connect(srv.Addr())
	defer out.Close()
	p := NewPublisher(t.Context(), out)
	p.Readings(&hypepb.Readings{Threshold: 5})
	p.Clip(&clipperpb.Clip{Id: "xqc-1"})
	if got := wait(t, readings, "readings"); got != 5 {
		t.Errorf("threshold %v", got)
	}
	if got := wait(t, clips, "clip"); got != "xqc-1" {
		t.Errorf("clip %q", got)
	}

	srv.Close()
	if err := srv.Restart(); err != nil {
		t.Fatal(err)
	}
	wait(t, joined, "second join")
	p.Clip(&clipperpb.Clip{Id: "xqc-2"})
	if got := wait(t, clips, "clip after restart"); got != "xqc-2" {
		t.Errorf("clip %q", got)
	}
}

// A listener that stays connected without being subscribed would leave the dashboard silently frozen.
func TestRejoinsWhenConnectedButNotSubscribed(t *testing.T) {
	for name, misbehave := range map[string]func(*server.Peer){
		"subscription refused": func(c *server.Peer) { c.WriteError("ERR not ready") },
		"no answer at all":     func(*server.Peer) {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, err := server.NewServer("127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer srv.Close()
			var calls atomic.Int32
			if err := srv.Register("SUBSCRIBE", func(c *server.Peer, _ string, topics []string) {
				if calls.Add(1) == 1 {
					misbehave(c)
					return
				}
				for i, topic := range topics {
					c.WriteLen(3)
					c.WriteBulk("subscribe")
					c.WriteBulk(topic)
					c.WriteInt(i + 1)
				}
			}); err != nil {
				t.Fatal(err)
			}
			joined := make(chan bool, 10)
			rdb := Connect(srv.Addr().String())
			defer rdb.Close()
			go Listener{Joined: func() { joined <- true }}.Listen(t.Context(), rdb)
			wait(t, joined, "join")
		})
	}
}

func TestListenEndsWithItsContext(t *testing.T) {
	rdb := Connect(miniredis.RunT(t).Addr())
	defer rdb.Close()
	ctx, cancel := context.WithCancel(t.Context())
	joined, ended := make(chan bool, 10), make(chan bool)
	go func() {
		Listener{Joined: func() { joined <- true }}.Listen(ctx, rdb)
		close(ended)
	}()
	wait(t, joined, "join")
	begin := time.Now()
	cancel()
	wait(t, ended, "the end")
	if d := time.Since(begin); d > time.Second {
		t.Errorf("took %v to stop", d)
	}
}

func TestPublisherNeverBlocks(t *testing.T) {
	srv := miniredis.RunT(t)
	addr := srv.Addr()
	srv.Close()
	rdb := Connect(addr)
	defer rdb.Close()
	p := NewPublisher(t.Context(), rdb)
	begin := time.Now()
	for range 3 * queueSize {
		p.Readings(&hypepb.Readings{})
	}
	if d := time.Since(begin); d > time.Second {
		t.Errorf("took %v with Redis down", d)
	}
}
