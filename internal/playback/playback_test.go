package playback

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
	"github.com/AbiPatti/hype-clip/internal/hype"
	"github.com/AbiPatti/hype-clip/internal/score"
	"github.com/AbiPatti/hype-clip/rpc/hypepb"
)

func TestPlayMovesChatToNowAndKeepsItsPace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		begin := time.Date(2026, 1, 1, 17, 0, 0, 0, time.UTC)
		r := &Recording{Start: begin.Add(100 * time.Second), End: begin.Add(110 * time.Second),
			seconds:  map[int64][]chat.Message{},
			channels: []channel{{name: "xqc", first: begin.Unix(), last: begin.Unix() + 109}}}
		spoken := begin.Add(105*time.Second + 300*time.Millisecond)
		r.seconds[spoken.Unix()] = []chat.Message{{ChannelLogin: "xqc", UserID: "1", Text: "hi",
			SentAt: spoken.Add(-time.Second), ReceivedAt: spoken}}

		sc := score.DefaultConfig()
		srv := hype.NewServer(hype.NewScorer(sc, score.NewMemoryStore(sc.History())))
		early, total := 0, 0
		started := time.Now()
		isReady := false
		srv.OnReadings = func(x *hypepb.Readings) {
			total++
			if !isReady {
				early++
				return
			}
			if at := x.Readings[0].Score.At.AsTime(); time.Since(at).Abs() > time.Second {
				t.Errorf("reading for %v arrived at %v", at, time.Now())
			}
		}
		if err := r.Play(t.Context(), srv, func() { isReady = true }); err != nil {
			t.Fatal(err)
		}
		if early != 100 || total != 110 {
			t.Errorf("%d readings before the start, %d in total", early, total)
		}
		if d := time.Since(started).Round(time.Second); d != 10*time.Second {
			t.Errorf("10 seconds of chat took %v", d)
		}
	})
}

func TestLoadExplainsWhatIsWrong(t *testing.T) {
	for _, day := range []string{"yesterday", "2026-01-01"} {
		if _, err := Load(t.Context(), t.TempDir(), day, ""); err == nil {
			t.Errorf("%q was accepted", day)
		}
	}
	begin := time.Date(2026, 1, 1, 23, 30, 20, 0, time.Local)
	for in, want := range map[string]time.Time{
		"23:30": time.Date(2026, 1, 1, 23, 30, 0, 0, time.Local),
		"00:10": time.Date(2026, 1, 2, 0, 10, 0, 0, time.Local),
	} {
		if got, err := clock(in, begin); err != nil || !got.Equal(want) {
			t.Errorf("clock(%s) = %v, %v", in, got, err)
		}
	}
	if _, err := clock("5pm", begin); err == nil {
		t.Error("5pm was accepted")
	}
}
