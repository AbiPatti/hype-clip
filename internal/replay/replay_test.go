package replay

import (
	"context"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
	"github.com/AbiPatti/hype-clip/internal/score"
	"github.com/AbiPatti/hype-clip/internal/twitch"
)

const base = 1_800_000_000

func at(sec int) time.Time { return time.Unix(base+int64(sec), 0) }

func clip(id, creator string, start, end int) ViewerClip {
	return ViewerClip{ID: id, Creator: creator, Start: at(start), End: at(end)}
}

func TestJudge(t *testing.T) {
	moments := []Moment{{Clips: []ViewerClip{clip("a", "x", 100, 130)}}, {Clips: []ViewerClip{clip("b", "y", 500, 560)}}}
	for _, tc := range []struct {
		name  string
		picks []int64
		want  Grade
	}{
		{"nothing picked", nil, Grade{0, 0, 2, 0}},
		{"same video", []int64{base + 125}, Grade{1, 1, 2, 1}},
		{"exactly half the video", []int64{base + 140}, Grade{1, 1, 2, 1}},
		{"less than half", []int64{base + 141}, Grade{1, 0, 2, 0}},
		{"two picks of one moment", []int64{base + 525, base + 555}, Grade{2, 2, 2, 1}},
		{"far away", []int64{base + 300}, Grade{1, 0, 2, 0}},
	} {
		if got := Judge(tc.picks, moments); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestF2FavorsRecall(t *testing.T) {
	catchesMore, morePrecise := Grade{100, 40, 10, 8}, Grade{100, 80, 10, 4}
	if catchesMore.F2() <= morePrecise.F2() {
		t.Error("missing moments should cost more than dull picks")
	}
	if (Grade{}).F2() != 0 {
		t.Error("an empty grade should be 0")
	}
}

func TestMomentsDontChainOrCountTwice(t *testing.T) {
	// Each clip overlaps the next, but the first and last show different things.
	m := Moments([]ViewerClip{clip("a", "p1", 0, 30), clip("b", "p2", 10, 40), clip("c", "p3", 20, 50), clip("d", "p4", 45, 75), clip("e", "p4", 300, 330)})
	if len(m) != 3 || m[0].Clippers != 3 {
		t.Fatalf("got %+v", m)
	}
	n := 0
	for _, x := range m {
		n += len(x.Clips)
	}
	if n != 5 {
		t.Errorf("5 clips became %d", n)
	}
}

func TestHighlightsKeepTheMostClipped(t *testing.T) {
	var clips []ViewerClip
	for i := range 30 {
		clips = append(clips, clip(fmt.Sprint(i), "solo", i*100, i*100+30))
	}
	clips = append(clips, clip("popular", "other", 2900, 2930))
	h := Highlights(clips, time.Hour)
	if len(h) != perHour || h[0].Clippers != 2 {
		t.Errorf("got %d highlights, the first clipped by %d", len(h), h[0].Clippers)
	}
	if len(Highlights(clips[:3], time.Hour)) != 3 {
		t.Error("a quiet channel should keep all its moments")
	}
}

func TestViewersLeavesOutClippingServices(t *testing.T) {
	l := NewLabels()
	for i := range manyChannels {
		l.Clips[fmt.Sprint(i)] = []ViewerClip{clip("s", "service", 0, 30), clip("f", fmt.Sprint("fan", i), 0, 30)}
	}
	for channel, clips := range l.Viewers() {
		if len(clips) != 1 || clips[0].Creator == "service" {
			t.Errorf("%s: %+v", channel, clips)
		}
	}
}

func TestPicksIgnoreTheVerdictOfOtherSettings(t *testing.T) {
	var samples []score.Sample
	for i := range 10 {
		samples = append(samples, score.Sample{At: at(i), Ready: true, Chatters: 50, Score: 6, Spike: i == 2})
	}
	strict := score.DefaultConfig()
	strict.Threshold = 7
	if p := Picks(samples, strict); len(p) != 0 {
		t.Errorf("picked %v below the threshold", p)
	}
	strict.Threshold = 6
	if p := Picks(samples, strict); len(p) != 1 {
		t.Errorf("want one pick, got %v", p)
	}
	if !samples[2].Spike {
		t.Error("the samples were changed, so the next settings would see them differently")
	}
}

func TestBestStaysWithinBudget(t *testing.T) {
	hour := &Channel{First: base, Last: base + 3599}
	cases := []Case{{Channel: hour}, {Channel: hour}}
	spam := Trial{Config: score.Config{Window: 1}, Grades: []Grade{{60, 30, 10, 10}, {5, 5, 10, 5}}}
	fair := Trial{Config: score.Config{Window: 2}, Grades: []Grade{{15, 5, 10, 5}, {5, 2, 10, 2}}}
	if got := Best([]Trial{spam, fair}, cases, -1); got.Config != fair.Config {
		t.Error("clipping nonstop won")
	}
	held := HeldOut([]Trial{spam, fair}, cases)
	if held[0].Config != spam.Config || held[1].Config != fair.Config {
		t.Error("a case influenced the settings it is graded with")
	}
}

func TestBlindKeepsItsDistance(t *testing.T) {
	picks := Blind(rand.New(rand.NewPCG(1, 1)), 20, base, base+7200, 60)
	if len(picks) != 20 {
		t.Fatalf("got %d picks", len(picks))
	}
	for i, a := range picks {
		for _, b := range picks[:i] {
			if max(a-b, b-a) < 60 {
				t.Errorf("%d and %d are too close", a, b)
			}
		}
	}
	if n := len(Blind(rand.New(rand.NewPCG(1, 1)), 50, base, base+60, 60)); n > 2 {
		t.Errorf("%d picks don't fit in a minute", n)
	}
}

func TestReplayFindsABurst(t *testing.T) {
	c := &Channel{Name: "c", First: base, Last: base + 399}
	for sec := range 400 {
		n := 2
		if sec >= 300 && sec < 306 {
			n = 30
		}
		var msgs []chat.Message
		for i := range n {
			msgs = append(msgs, chat.Message{ChannelLogin: "c", UserID: fmt.Sprint(sec, i), Text: "wow"})
		}
		c.seconds = append(c.seconds, msgs)
	}
	cfg := score.DefaultConfig()
	samples, err := c.Score(context.Background(), cfg, score.NewMemoryStore(cfg.History()))
	if err != nil {
		t.Fatal(err)
	}
	if p := Picks(samples, cfg); len(p) != 1 || p[0] < base+300 || p[0] > base+306 {
		t.Errorf("got %v", p)
	}
}

type fakeTwitch struct{ clips []twitch.Clip }

func (f fakeTwitch) AllClipsBetween(context.Context, string, time.Time, time.Time) ([]twitch.Clip, error) {
	return f.clips, nil
}
func (fakeTwitch) Broadcasts(context.Context, string) ([]twitch.Video, error) {
	return []twitch.Video{{ID: "v", CreatedAt: at(-1000)}}, nil
}

func TestFetchPlacesClipsAndKeepsOldOnes(t *testing.T) {
	offset := func(n int) *int { return &n }
	l := NewLabels()
	l.Clips["c"] = []ViewerClip{clip("old", "x", 10, 40)}
	c := &Channel{Name: "c", First: base, Last: base + 999}
	unplaced, err := l.Fetch(context.Background(), fakeTwitch{[]twitch.Clip{
		{ID: "new", VideoID: "v", VODOffset: offset(1100), Duration: 30, CreatedAt: at(103)},
		{ID: "before", VideoID: "v", VODOffset: offset(1010), Duration: 30, CreatedAt: at(12)},
		{ID: "old", CreatedAt: at(42)},                // known, but its broadcast is gone now
		{ID: "lost", CreatedAt: at(50), Duration: 30}, // never placed
	}}, c)
	if err != nil {
		t.Fatal(err)
	}
	got := l.Clips["c"]
	if unplaced != 1 || len(got) != 2 || got[0].ID != "old" || got[1].ID != "new" {
		t.Fatalf("unplaced %d, clips %+v", unplaced, got)
	}
	if !got[1].Start.Equal(at(70)) || !got[1].End.Equal(at(100)) {
		t.Errorf("placed at %v to %v; Twitch's offset is the end of a clip", got[1].Start, got[1].End)
	}
}
