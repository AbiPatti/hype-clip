package hype

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
	"github.com/AbiPatti/hype-clip/internal/score"
	"github.com/AbiPatti/hype-clip/rpc/clipperpb"
)

type flakyClipper struct {
	clipperpb.ClipperService
	failures int
	got      []*clipperpb.CreateClipRequest
}

func (f *flakyClipper) CreateClip(_ context.Context, r *clipperpb.CreateClipRequest) (*clipperpb.Clip, error) {
	if f.failures > 0 {
		f.failures--
		return nil, errors.New("connection refused")
	}
	f.got = append(f.got, r)
	return &clipperpb.Clip{}, nil
}

func TestClipSenderRetriesAndReportsOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &flakyClipper{failures: 3}
		c := NewClipSender(t.Context(), f)
		c.Send(Spike{Sample: score.Sample{Channel: "xqc", At: time.Now()}, FoundAt: time.Now()})
		time.Sleep(time.Minute)
		synctest.Wait()
		if len(f.got) != 1 || f.got[0].ChannelLogin != "xqc" {
			t.Errorf("delivered %v", f.got)
		}
		if n := c.Notes(); len(n) != 2 {
			t.Errorf("notes: %q", n)
		}
	})
}

func TestSpikeCarriesItsTrigger(t *testing.T) {
	cfg := score.DefaultConfig()
	s := NewScorer(cfg, score.NewMemoryStore(cfg.History()))
	const begin = 1_700_000_000
	for sec := int64(begin); sec < begin+130; sec++ {
		n := 1
		if sec >= begin+120 {
			n = 30
		}
		in := score.Second{Unix: sec, Channels: []string{"xqc"}}
		for i := range n {
			at := time.Unix(sec, int64(i+1)*1e6)
			in.Messages = append(in.Messages, chat.Message{ChannelLogin: "xqc", ChannelID: "42",
				UserID: string(rune('a' + i)), Text: "hi", ReceivedAt: at, SentAt: at.Add(-time.Second)})
		}
		_, spikes, err := s.Score(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		if len(spikes) == 0 {
			continue
		}
		x := spikes[0]
		want := x.At.Add(-2 * time.Second).Add(time.Millisecond)
		if x.ChannelID != "42" || !x.Trigger.ReceivedAt.Equal(want) {
			t.Errorf("channel ID %q, trigger %v, want %v", x.ChannelID, x.Trigger.ReceivedAt, want)
		}
		return
	}
	t.Fatal("no spike")
}

func TestWordsLeaveOutNamesFillerAndOneOffs(t *testing.T) {
	r := newRecent(5)
	now := time.Now()
	for _, text := range []string{"the @someone KEKW haha", "the @someone KEKW haha", "KEKW KEKW secret"} {
		r.add(chat.Message{ChannelLogin: "xqc", Text: text, ReceivedAt: now, Emotes: []chat.Emote{{ID: "7tv:1", Name: "KEKW"}}})
	}
	got := r.words("xqc", now, 10)
	if len(got) != 2 || got[0] != (Word{"KEKW", 3, "7tv:1"}) || got[1] != (Word{"haha", 2, ""}) {
		t.Errorf("got %v", got)
	}
}
