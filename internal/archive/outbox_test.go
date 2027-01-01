package archive

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/AbiPatti/hype-clip/internal/clipper"
	"github.com/AbiPatti/hype-clip/internal/history"
)

// stream records what it is sent. While down it fails; while deaf it stores the event but the answer is lost.
type stream struct {
	mu         sync.Mutex // the outbox sends from its own goroutine
	down, deaf bool
	got        []string
}

// restore ends whatever was wrong.
func (s *stream) restore() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down, s.deaf = false, false
}

func (s *stream) send(_ context.Context, e history.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.down {
		return errors.New("no route to host")
	}
	s.got = append(s.got, e.ID)
	if s.deaf {
		return errors.New("timed out")
	}
	return nil
}

func start(t *testing.T, path string, s *stream) (*Outbox, func()) {
	t.Helper()
	o, err := Open(path, s.send, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { o.Run(ctx); close(done) }()
	return o, func() { cancel(); <-done }
}

func clip(id string) clipper.Clip { return clipper.Clip{ID: id, Channel: "xqc", Status: clipper.Ready} }

func check(t *testing.T, s *stream, want ...string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Equal(s.got, want) {
		t.Errorf("sent %v, want %v", s.got, want)
	}
}

func TestSendsOnceAcrossRestarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path, s := filepath.Join(t.TempDir(), "sent.txt"), &stream{}
		o, stop := start(t, path, s)
		o.Add(clip("a"))
		o.Add(clip("a"))
		o.Add(clip("b"))
		synctest.Wait()
		stop()
		check(t, s, "a", "b")

		o, stop = start(t, path, s)
		o.Add(clip("a"))
		o.Add(clip("b"))
		o.Add(clip("c"))
		synctest.Wait()
		stop()
		check(t, s, "a", "b", "c")
	})
}

func TestOutageDelaysButKeepsOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &stream{down: true}
		o, stop := start(t, filepath.Join(t.TempDir(), "sent.txt"), s)
		defer stop()
		o.Add(clip("a"))
		o.Add(clip("b"))
		time.Sleep(time.Hour)
		synctest.Wait()
		check(t, s)
		s.restore()
		time.Sleep(maxBackoff)
		synctest.Wait()
		check(t, s, "a", "b")
	})
}

func TestStoppedDuringOutageIsSentNextTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path, s := filepath.Join(t.TempDir(), "sent.txt"), &stream{down: true}
		o, stop := start(t, path, s)
		o.Add(clip("a"))
		time.Sleep(time.Minute)
		stop()
		s.restore()
		o, stop = start(t, path, s)
		defer stop()
		o.Add(clip("a"))
		synctest.Wait()
		check(t, s, "a")
	})
}

func TestLostAnswerSendsAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &stream{deaf: true}
		o, stop := start(t, filepath.Join(t.TempDir(), "sent.txt"), s)
		defer stop()
		o.Add(clip("a"))
		synctest.Wait()
		s.restore()
		time.Sleep(maxBackoff)
		synctest.Wait()
		check(t, s, "a", "a")
	})
}

func TestCutOffLineOnlyAffectsItself(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path, s := filepath.Join(t.TempDir(), "sent.txt"), &stream{}
		if err := os.WriteFile(path, []byte("xqc-1\nxqc-2"[:8]), 0o644); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			o, stop := start(t, path, s)
			o.Add(clip("xqc-1"))
			o.Add(clip("xqc-2"))
			synctest.Wait()
			stop()
		}
		check(t, s, "xqc-2")
	})
}

func TestKinesisRequest(t *testing.T) {
	var got struct {
		StreamName, PartitionKey string
		Data                     []byte
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		w.Write([]byte(`{"SequenceNumber":"1","ShardId":"shardId-0"}`))
	}))
	defer srv.Close()
	for k, v := range map[string]string{"AWS_ENDPOINT_URL": srv.URL, "AWS_REGION": "us-east-1", "AWS_ACCESS_KEY_ID": "test", "AWS_SECRET_ACCESS_KEY": "test"} {
		t.Setenv(k, v)
	}
	send, err := Kinesis(t.Context(), "clips")
	if err != nil {
		t.Fatal(err)
	}
	c := clip("xqc-1")
	c.SpikeAt, c.URL = time.Unix(1, 0), "https://clips/A"
	if err := send(t.Context(), event(c)); err != nil {
		t.Fatal(err)
	}
	e, err := history.Parse(got.Data)
	if err != nil || e.URL != c.URL || got.StreamName != "clips" || got.PartitionKey != "xqc" {
		t.Errorf("sent %+v (%+v), %v", got, e, err)
	}
}

func TestKinesisNeedsRegion(t *testing.T) {
	for k, v := range map[string]string{"AWS_REGION": "", "AWS_DEFAULT_REGION": "", "AWS_CONFIG_FILE": "none", "AWS_SHARED_CREDENTIALS_FILE": "none"} {
		t.Setenv(k, v)
	}
	if _, err := Kinesis(t.Context(), "clips"); err == nil {
		t.Error("no error without a region")
	}
}
