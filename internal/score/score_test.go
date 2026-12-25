package score

import (
	"context"
	"fmt"
	"testing"

	"github.com/AbiPatti/hype-clip/internal/chat"
)

type sim struct {
	t      *testing.T
	e      *Engine
	now    int64
	spikes []int64
	last   Sample
}

func newSim(t *testing.T) *sim {
	cfg := DefaultConfig()
	return newSimOn(t, NewMemoryStore(cfg.History()))
}

func newSimOn(t *testing.T, store Store) *sim {
	return &sim{t: t, e: NewEngine(DefaultConfig(), store), now: 1_800_000_000}
}

// run sends perSec messages each second from the given number of users.
func (s *sim) run(seconds, perSec, users int, edit func(*chat.Message)) {
	s.t.Helper()
	n := 0
	for range seconds {
		var msgs []chat.Message
		for range perSec {
			m := chat.Message{ChannelLogin: "c", UserID: fmt.Sprint(n % users), Text: "hi"}
			if edit != nil {
				edit(&m)
			}
			msgs = append(msgs, m)
			n++
		}
		s.second(msgs)
	}
}

func (s *sim) second(msgs []chat.Message) {
	s.t.Helper()
	samples, err := s.e.Score(context.Background(), Second{s.now, []string{"c"}, msgs})
	if err != nil {
		s.t.Fatal(err)
	}
	s.now++
	for _, x := range samples {
		s.last = x
		if x.Spike {
			s.spikes = append(s.spikes, s.now)
		}
	}
}

func (s *sim) want(n int) {
	s.t.Helper()
	if len(s.spikes) != n {
		s.t.Fatalf("got %d spikes, want %d (last sample %+v)", len(s.spikes), n, s.last)
	}
}

func TestBurstFiresOnceAndQuickly(t *testing.T) {
	s := newSim(t)
	s.run(300, 2, 1000, nil)
	s.want(0)
	begin := s.now
	s.run(20, 20, 1000, nil)
	s.want(1)
	if took := s.spikes[0] - begin; took > 3 {
		t.Errorf("spike after %ds, want at most 3s", took)
	}
}

func TestSameThresholdFitsBigAndSmallChats(t *testing.T) {
	for _, normal := range []int{1, 50} {
		s := newSim(t)
		s.run(300, normal, 5000, nil)
		s.want(0)
		s.run(10, normal*5, 5000, nil)
		s.want(1)
	}
}

func TestNotHype(t *testing.T) {
	cases := map[string]func(*sim){
		"one spammer":     func(s *sim) { s.run(20, 20, 1, nil) },
		"giveaway":        func(s *sim) { s.run(20, 20, 1000, func(m *chat.Message) { m.Text = "!join" }) },
		"bot":             func(s *sim) { s.run(20, 20, 1000, func(m *chat.Message) { m.UserLogin = "nightbot" }) },
		"back from break": func(s *sim) { s.run(120, 0, 1, nil); s.run(50, 20, 1000, nil) },
	}
	for name, burst := range cases {
		t.Run(name, func(t *testing.T) {
			s := newSim(t)
			s.run(300, 2, 1000, nil)
			burst(s)
			s.want(0)
		})
	}
}

func TestStaysQuietDuringWarmup(t *testing.T) {
	s := newSim(t)
	s.run(20, 1, 1000, nil)
	s.run(10, 30, 1000, nil)
	s.want(0)
}

func TestCooldown(t *testing.T) {
	s := newSim(t)
	s.run(300, 2, 1000, nil)
	s.run(5, 20, 1000, nil)
	s.run(15, 2, 1000, nil)
	s.run(5, 40, 1000, nil) // second burst inside the cooldown
	s.run(300, 2, 1000, nil)
	s.want(1)
	s.run(5, 40, 1000, nil)
	s.want(2)
}

func TestEmotesAmplify(t *testing.T) {
	scoreWith := func(edit func(*chat.Message)) float64 {
		s := newSim(t)
		s.run(300, 2, 1000, nil)
		s.run(3, 10, 1000, edit)
		return s.last.Score
	}
	plain := scoreWith(nil)
	emotes := scoreWith(func(m *chat.Message) { m.Emotes = []chat.Emote{{Name: "KEKW"}} })
	if emotes <= plain {
		t.Errorf("emotes %.2f should beat plain %.2f", emotes, plain)
	}
}
