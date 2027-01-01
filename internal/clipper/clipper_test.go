package clipper

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/AbiPatti/hype-clip/internal/twitch"
	"github.com/AbiPatti/hype-clip/rpc/clipperpb"
)

var errTimeout = errors.New("connection timed out")

// fakeTwitch answers each create call with the next entry of errs, then succeeds.
type fakeTwitch struct {
	errs       []error
	lostMakes  bool // calls that end in errTimeout made a clip anyway
	neverReady bool

	lengths []time.Duration
	clips   []twitch.Clip
}

func (f *fakeTwitch) UsersByLogin(_ context.Context, l []string) ([]twitch.User, error) {
	if l[0] == "nobody" {
		return nil, nil
	}
	return []twitch.User{{ID: "42", Login: l[0]}}, nil
}

func (f *fakeTwitch) CreateClip(_ context.Context, id, _ string, d time.Duration) (string, error) {
	n := len(f.lengths)
	f.lengths = append(f.lengths, d)
	var err error
	if n < len(f.errs) {
		err = f.errs[n]
	}
	if err != nil && (err != errTimeout || !f.lostMakes) {
		return "", err
	}
	c := twitch.Clip{ID: string(rune('A' + n)), CreatorID: "me", CreatedAt: time.Now(), Duration: d.Seconds()}
	c.URL = "https://clips/" + c.ID
	f.clips = append(f.clips, c)
	return c.ID, err
}

func (f *fakeTwitch) ClipsByID(_ context.Context, ids ...string) ([]twitch.Clip, error) {
	for _, c := range f.clips {
		// Real clips take a few seconds to appear.
		if c.ID == ids[0] && !f.neverReady && time.Since(c.CreatedAt) > 3*time.Second {
			return []twitch.Clip{c}, nil
		}
	}
	return nil, nil
}

func (f *fakeTwitch) ClipsBetween(_ context.Context, _ string, from, to time.Time) ([]twitch.Clip, error) {
	out := []twitch.Clip{{ID: "stranger", CreatorID: "someone else"}}
	for _, c := range f.clips {
		if !c.CreatedAt.Before(from) && !c.CreatedAt.After(to) {
			out = append(out, c)
		}
	}
	return out, nil
}

func start(t *testing.T, tw Twitch, path string) (*Service, func()) {
	t.Helper()
	j, err := OpenJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{Twitch: tw, UserID: "me", Journal: j, Log: slog.New(slog.DiscardHandler), MaxPerHour: 30}
	s.Start(ctx)
	return s, func() {
		cancel()
		s.Wait()
		j.Close()
	}
}

func spike(channel string, age time.Duration) *clipperpb.CreateClipRequest {
	return &clipperpb.CreateClipRequest{ChannelLogin: channel, ChannelId: "42", SpikeAt: timestamppb.New(time.Now().Add(-age)), Score: 6}
}

func TestOutcomes(t *testing.T) {
	refused := &twitch.APIError{Status: 404, Message: "not live"}
	down := &twitch.APIError{Status: 503}
	always := func(err error) (out []error) {
		for range 100 {
			out = append(out, err)
		}
		return out
	}
	for name, tc := range map[string]struct {
		twitch  fakeTwitch
		channel string
		age     time.Duration
		want    Status
		asks    int // -1: don't check
		length  time.Duration
		extras  int
	}{
		"fresh":                  {want: Ready, asks: 1, length: 30 * time.Second},
		"late spikes get longer": {age: 20 * time.Second, want: Ready, asks: 1, length: 50 * time.Second},
		"at most a minute":       {age: 39 * time.Second, want: Ready, asks: 1, length: 60 * time.Second},
		"too late":               {age: 3 * time.Minute, want: Missed},
		"refusal is final":       {twitch: fakeTwitch{errs: []error{refused}}, want: Refused, asks: 1},
		"recovers":               {twitch: fakeTwitch{errs: []error{down, errTimeout}}, want: Ready, asks: 3},
		"finds the copy":         {twitch: fakeTwitch{errs: []error{errTimeout}, lostMakes: true}, want: Ready, asks: 2, extras: 1},
		"adopts a lost clip":     {twitch: fakeTwitch{errs: always(errTimeout), lostMakes: true}, want: Ready, asks: -1, extras: -1},
		"twitch stays down":      {twitch: fakeTwitch{errs: always(down)}, want: Failed, asks: -1},
		"never finished":         {twitch: fakeTwitch{neverReady: true}, want: Failed, asks: 1},
		"unknown channel":        {channel: "nobody", want: Refused},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, stop := start(t, &tc.twitch, "")
				defer stop()
				r := spike("xqc", tc.age)
				if tc.channel != "" {
					r.ChannelLogin, r.ChannelId = tc.channel, ""
				}
				if _, err := s.CreateClip(t.Context(), r); err != nil {
					t.Fatal(err)
				}
				s.Wait()
				c := s.Journal.All()[0]
				if c.Status != tc.want {
					t.Fatalf("status %s (%s), want %s", c.Status, c.Reason, tc.want)
				}
				if tc.asks >= 0 && len(tc.twitch.lengths) != tc.asks {
					t.Errorf("asked %d times, want %d", len(tc.twitch.lengths), tc.asks)
				}
				if tc.length > 0 && tc.twitch.lengths[0].Round(time.Second) != tc.length {
					t.Errorf("asked for %v, want %v", tc.twitch.lengths[0], tc.length)
				}
				if tc.extras >= 0 && len(c.Extras) != tc.extras {
					t.Errorf("extras %v, want %d", c.Extras, tc.extras)
				}
				if c.Status != Ready && c.Reason == "" {
					t.Error("no reason given")
				}
			})
		})
	}
}

func TestRateLimitWaitsForReset(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		begin := time.Now()
		tw := &fakeTwitch{errs: []error{&twitch.APIError{Status: 429, RetryAt: begin.Add(10 * time.Second)}}}
		s, stop := start(t, tw, "")
		defer stop()
		s.CreateClip(t.Context(), spike("xqc", 0))
		s.Wait()
		c := s.Journal.All()[0]
		if took := c.CreatedAt.Sub(begin); c.Status != Ready || took != 10*time.Second {
			t.Errorf("status %s after %v, want ready after 10s", c.Status, took)
		}
	})
}

func TestRepeatsOverlapsAndHourlyLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tw := &fakeTwitch{}
		s, stop := start(t, tw, "")
		defer stop()
		s.MaxPerHour = 2
		send := func(r *clipperpb.CreateClipRequest) clipperpb.ClipStatus {
			c, err := s.CreateClip(t.Context(), r)
			if err != nil {
				t.Fatal(err)
			}
			s.Wait()
			return c.Status
		}
		first := spike("xqc", 0)
		send(first)
		if got := send(first); got != clipperpb.ClipStatus_CLIP_STATUS_READY {
			t.Errorf("a repeat returned %v, want the finished clip", got)
		}
		skipped := clipperpb.ClipStatus_CLIP_STATUS_SKIPPED
		if got := send(spike("xqc", 0)); got != skipped {
			t.Errorf("overlapping spike: %v", got)
		}
		send(spike("tarik", 0))
		if got := send(spike("clix", 0)); got != skipped {
			t.Errorf("over the hourly limit: %v", got)
		}
		time.Sleep(time.Hour)
		send(spike("clix", 0))
		if len(tw.lengths) != 3 {
			t.Errorf("asked Twitch %d times, want 3", len(tw.lengths))
		}
	})
}

func TestRestartContinues(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "clips.jsonl")
		tw := &fakeTwitch{errs: []error{&twitch.APIError{Status: 503}}}
		s, stop := start(t, tw, path)
		s.CreateClip(t.Context(), spike("xqc", 0)) // fails once, then is stopped while waiting to retry
		synctest.Wait()
		stop()
		if got := s.Journal.All()[0].Status; got != Creating {
			t.Fatalf("status after stopping: %s", got)
		}

		s, stop = start(t, tw, path)
		time.Sleep(time.Second) // created, not confirmed
		stop()
		if got := s.Journal.All()[0].Status; got != Processing {
			t.Fatalf("status after second stop: %s", got)
		}

		s, stop = start(t, tw, path)
		s.Wait()
		stop()
		if got := s.Journal.All(); len(got) != 1 || got[0].Status != Ready || len(tw.clips) != 1 {
			t.Errorf("got %+v and %d clips on Twitch, want one ready clip", got, len(tw.clips))
		}
	})
}

func TestJournalSurvivesACutOffLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clips.jsonl")
	if err := os.WriteFile(path, []byte(`{"id":"a-1","status":"ready"}`+"\n"+`{"id":"b-2","sta`), 0o644); err != nil {
		t.Fatal(err)
	}
	for want := 2; want <= 3; want++ {
		j, err := OpenJournal(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := j.Save(Clip{ID: string(rune('a'+want)) + "-9", Status: Ready}); err != nil {
			t.Fatal(err)
		}
		if got := j.All(); len(got) != want || got[want-1].ID != "a-1" {
			t.Errorf("got %+v, want %d clips", got, want)
		}
		j.Close()
	}
}

func TestBadRequests(t *testing.T) {
	s, stop := start(t, &fakeTwitch{}, "")
	defer stop()
	for name, r := range map[string]*clipperpb.CreateClipRequest{
		"no channel": {SpikeAt: timestamppb.Now()},
		"no time":    {ChannelLogin: "xqc"},
		"future":     spike("xqc", -time.Hour),
	} {
		if _, err := s.CreateClip(t.Context(), r); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestReadyClipsAreOfferedAgainAfterRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "clips.jsonl")
		var mu sync.Mutex // every clip is offered from its own goroutine
		var got []string
		run := func(channels ...string) {
			j, err := OpenJournal(path)
			if err != nil {
				t.Fatal(err)
			}
			defer j.Close()
			ctx, cancel := context.WithCancel(t.Context())
			s := &Service{Twitch: &fakeTwitch{}, UserID: "me", Journal: j, Log: slog.New(slog.DiscardHandler), MaxPerHour: 30}
			s.OnReady = func(c Clip) {
				mu.Lock()
				defer mu.Unlock()
				got = append(got, c.Channel)
			}
			s.Start(ctx)
			for _, c := range channels {
				if _, err := s.CreateClip(ctx, spike(c, 0)); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Minute)
			}
			if _, err := s.CreateClip(ctx, spike("late", time.Hour)); err != nil {
				t.Fatal(err)
			}
			cancel()
			s.Wait()
		}
		run("a", "b")
		run()
		if want := []string{"a", "b", "a", "b"}; !slices.Equal(got, want) {
			t.Errorf("offered %v, want %v", got, want)
		}
	})
}
