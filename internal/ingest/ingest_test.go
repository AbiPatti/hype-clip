package ingest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
	"github.com/AbiPatti/hype-clip/internal/hype"
	"github.com/AbiPatti/hype-clip/internal/score"
	"github.com/AbiPatti/hype-clip/rpc/hypepb"
)

const start = 1_700_000_000

func at(sec int64) time.Time { return time.Unix(sec, 500_000_000) }

func msg(sec int64) chat.Message {
	return chat.Message{ChannelLogin: "c", UserID: "u", ReceivedAt: at(sec)}
}

// connected returns a buffer whose first watched second is start.
func connected() *Buffer {
	b := NewBuffer([]string{"c"}, at(start-1))
	b.SetConnected(true, at(start-1))
	return b
}

func seconds(b *Buffer) (out []int64, messages int) {
	for _, s := range b.Peek(1000, 1<<30) {
		out = append(out, s.Unix-start)
		messages += len(s.Messages)
	}
	return out, messages
}

func wantSeconds(t *testing.T, b *Buffer, messages int, want ...int64) {
	t.Helper()
	got, n := seconds(b)
	if fmt.Sprint(got) != fmt.Sprint(want) || n != messages {
		t.Errorf("got seconds %v with %d messages, want %v with %d", got, n, want, messages)
	}
}

func TestBufferQueuesSilentSecondsToo(t *testing.T) {
	b := connected()
	b.Add(msg(start))
	b.Add(msg(start + 2))
	b.Add(msg(start + 3)) // still in progress
	b.Close(at(start + 3))
	wantSeconds(t, b, 2, 0, 1, 2)
}

func TestLateMessageMovesToOpenSecond(t *testing.T) {
	b := connected()
	b.Close(at(start + 1))
	b.Add(msg(start))
	b.Close(at(start + 2))
	wantSeconds(t, b, 1, 0, 1)
}

func TestPartlyWatchedSecondsAreLeftOut(t *testing.T) {
	b := connected()
	b.Add(msg(start + 2))
	b.SetConnected(false, at(start+2))
	b.Close(at(start + 4))
	b.SetConnected(true, at(start+4))
	b.Add(msg(start + 4))
	b.Add(msg(start + 5))
	b.Close(at(start + 6))
	wantSeconds(t, b, 1, 0, 1, 5)
}

func TestSleepIsNotSilence(t *testing.T) {
	b := connected()
	b.Close(at(start + 2))
	b.Close(at(start + 60))
	b.Close(at(start + 62))
	wantSeconds(t, b, 0, 0, 1, 61)
}

func TestFullBufferDropsOldest(t *testing.T) {
	b := connected()
	for i := int64(1); i <= maxSeconds+10; i++ {
		b.Close(at(start + i))
	}
	got, _ := seconds(b)
	if len(got) != maxSeconds || got[0] != 10 {
		t.Errorf("kept %d seconds from %d, want %d from 10", len(got), got[0], maxSeconds)
	}
	if _, dropped := b.Held(); dropped != 10 {
		t.Errorf("reported %d dropped, want 10", dropped)
	}
}

// link breaks the connection to hype in different ways.
type link struct {
	next      http.Handler
	down      atomic.Bool // hype isn't there
	loseReply atomic.Bool // hype does the work but the answer never arrives
	calls     atomic.Int32
}

func (l *link) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.calls.Add(1)
	if l.down.Load() {
		panic(http.ErrAbortHandler)
	}
	if l.loseReply.Load() {
		l.next.ServeHTTP(httptest.NewRecorder(), r)
		panic(http.ErrAbortHandler)
	}
	l.next.ServeHTTP(w, r)
}

func newHype(store score.Store) (*hype.Server, http.Handler) {
	s := hype.NewServer(hype.NewScorer(score.DefaultConfig(), store))
	return s, hypepb.NewHypeServiceServer(s)
}

func TestNothingLostOrDoubledAcrossFailures(t *testing.T) {
	store := score.NewMemoryStore(score.DefaultConfig().History())
	service, handler := newHype(store)
	l := &link{next: handler}
	srv := httptest.NewServer(l)
	defer srv.Close()

	b := connected()
	s := &Sender{Buffer: b, Hype: hypepb.NewHypeServiceProtobufClient(srv.URL, srv.Client()), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	now := int64(start)
	chatFor := func(n int) {
		for range n {
			for range 4 {
				b.Add(msg(now))
			}
			now++
			b.Close(at(now))
			for s.send(context.Background()) {
			}
		}
	}

	chatFor(70)
	l.down.Store(true)
	chatFor(20)
	l.down.Store(false)
	service, l.next = newHype(store) // hype was restarted meanwhile
	l.loseReply.Store(true)
	chatFor(3)
	l.loseReply.Store(false)
	chatFor(1)

	if waiting, dropped := b.Held(); waiting != 0 || dropped != 0 {
		t.Errorf("waiting %d, dropped %d", waiting, dropped)
	}
	got := service.Latest()
	if len(got) != 1 || !got[0].Ready || got[0].Rate != 4 || got[0].Normal != 4 || got[0].At.Unix() != now {
		t.Errorf("want ready with rate and normal 4, got %+v", got)
	}
}

func TestRejectedBatchDoesNotBlockTheQueue(t *testing.T) {
	_, handler := newHype(score.NewMemoryStore(400))
	srv := httptest.NewServer(handler)
	defer srv.Close()
	future := time.Now().Add(time.Hour).Unix()
	b := NewBuffer([]string{"c"}, at(future-1))
	b.SetConnected(true, at(future-1))
	b.Close(at(future + 1))
	s := &Sender{Buffer: b, Hype: hypepb.NewHypeServiceProtobufClient(srv.URL, srv.Client()), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if !s.send(context.Background()) {
		t.Error("want the sender to move on")
	}
	wantSeconds(t, b, 0)
}

type brokenStore struct{ score.Store }

func (brokenStore) Count(context.Context, int64, map[string]*score.Tally, []score.Query) ([]score.Window, error) {
	return nil, errors.New("redis is down")
}

func TestSenderRetriesAndFlushesOnStop(t *testing.T) {
	store := score.NewMemoryStore(400)
	_, broken := newHype(brokenStore{store})
	service, working := newHype(store)
	l := &link{next: broken}
	var handler atomic.Value
	handler.Store(broken)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.calls.Add(1)
		handler.Load().(http.Handler).ServeHTTP(w, r)
	}))
	defer srv.Close()

	now := time.Now()
	b := NewBuffer([]string{"c"}, now)
	b.SetConnected(true, now.Add(-2*time.Second))
	s := &Sender{Buffer: b, Hype: hypepb.NewHypeServiceProtobufClient(srv.URL, srv.Client()), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()

	waitFor(t, func() bool { return l.calls.Load() >= 2 }) // failed, then retried
	handler.Store(working)
	waitFor(t, func() bool { return len(service.Latest()) == 1 })
	cancel()
	<-done
	if waiting, _ := b.Held(); waiting != 0 {
		t.Errorf("%d seconds left behind", waiting)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(8 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
	}
}
