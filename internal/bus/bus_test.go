package bus

import (
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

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
