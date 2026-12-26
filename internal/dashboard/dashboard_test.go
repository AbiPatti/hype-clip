package dashboard

import (
	"bufio"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/AbiPatti/hype-clip/rpc/clipperpb"
	"github.com/AbiPatti/hype-clip/rpc/dashboardpb"
	"github.com/AbiPatti/hype-clip/rpc/hypepb"
	"github.com/AbiPatti/hype-clip/rpc/ingestpb"
)

func heard(channel string, at time.Time) *hypepb.Readings {
	return &hypepb.Readings{Threshold: 5, Readings: []*hypepb.Reading{{
		Score: &hypepb.Score{Channel: channel, At: timestamppb.New(at)},
		Words: []*hypepb.Word{{Text: "LOL", Count: 3}},
	}}}
}

func TestBoardKeepsRecentHistory(t *testing.T) {
	b := newBoard()
	begin := time.Now().Truncate(time.Second)
	for i := range keep + 50 {
		b.add(heard("xqc", begin.Add(time.Duration(i)*time.Second)))
	}
	end := begin.Add((keep + 49) * time.Second)
	b.add(heard("xqc", end)) // a repeat
	got := b.snapshot(end)
	if len(got.Channels) != 1 || len(got.Channels[0].History) != keep {
		t.Fatalf("got %d channels", len(got.Channels))
	}
	h := got.Channels[0].History
	if !h[keep-1].Score.At.AsTime().Equal(end) || len(h[keep-1].Words) != 1 || len(h[0].Words) != 0 {
		t.Errorf("newest %v, words %v, oldest words %v", h[keep-1].Score.At.AsTime(), h[keep-1].Words, h[0].Words)
	}
	if b.only([]string{"xqc"}) || !b.only(nil) || len(b.snapshot(end).Channels) != 0 {
		t.Error("only is wrong")
	}
	b.add(heard("xqc", end))
	if n := len(b.snapshot(end.Add(time.Hour)).Channels); n != 0 {
		t.Errorf("%d channels still listed after an hour", n)
	}
}

// nextEvent reads one named event, skipping comments and settings.
func nextEvent(t *testing.T, r *bufio.Reader) (name, data string) {
	t.Helper()
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if v, ok := strings.CutPrefix(line, "event: "); ok {
			name = strings.TrimSpace(v)
		}
		if v, ok := strings.CutPrefix(line, "data: "); ok {
			return name, v
		}
	}
}

func TestPagesReceiveEventsAndShutdownEndsThem(t *testing.T) {
	s := NewServer(nil, nil, "")
	web := httptest.NewServer(s.Events())
	defer web.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, web.URL, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	r := bufio.NewReader(resp.Body)

	s.Readings(heard("xqc", time.Now()))
	if name, data := nextEvent(t, r); name != "readings" || !strings.Contains(data, `"emote_id"`) {
		t.Errorf("got %s %s", name, data)
	}
	s.Clip(&clipperpb.Clip{Id: "xqc-1", Status: clipperpb.ClipStatus_CLIP_STATUS_READY})
	if name, data := nextEvent(t, r); name != "clip" || !strings.Contains(data, "CLIP_STATUS_READY") {
		t.Errorf("got %s %s", name, data)
	}
	s.Close()
	for err == nil {
		_, err = r.ReadString('\n')
	}
	if ctx.Err() != nil {
		t.Error("the connection stayed open after Close")
	}
}

func TestSlowPageIsCutOffWithoutHoldingUpOthers(t *testing.T) {
	h := newHub()
	slow := h.join()
	for range maxBehind + 1 {
		h.send("resync", nil)
	}
	n := 0
	for range slow { // ends only if the page was disconnected
		n++
	}
	if n != maxBehind {
		t.Errorf("got %d events", n)
	}
	h.leave(slow) // must not panic after being cut off
}

func TestStatusChangesAreAnnounced(t *testing.T) {
	s := NewServer(nil, nil, "")
	page := s.hub.join()
	var broken error
	watching := []string{"xqc"}
	c := Checks{
		Clipper: func(context.Context) (bool, error) { return true, broken },
		Ingest: func(context.Context) (*ingestpb.Watching, error) {
			return &ingestpb.Watching{Channels: watching}, nil
		},
	}
	next := func() string {
		if len(page) == 0 {
			return "nothing"
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(string(<-page), "event: "), "\n")
		return name
	}
	broken = errors.New("down")
	s.check(t.Context(), c)
	s.check(t.Context(), c)
	if a, b := next(), next(); a != "status" || b != "nothing" {
		t.Errorf("one change sent %s, %s", a, b)
	}
	broken = nil
	s.check(t.Context(), c)
	if a, b := next(), next(); a != "status" || b != "resync" {
		t.Errorf("clipper coming back sent %s, %s", a, b)
	}
	st, _ := s.GetStatus(t.Context(), &dashboardpb.GetStatusRequest{})
	if !st.Clipper || !st.Practice || !st.Ingest || len(st.Watching) != 1 {
		t.Errorf("status %v", st)
	}

	s.board.add(heard("xqc", time.Now()))
	watching = nil
	s.check(t.Context(), c)
	if a, b := next(), next(); a != "status" || b != "resync" || len(s.board.snapshot(time.Now()).Channels) != 0 {
		t.Errorf("stopping sent %s, %s", a, b)
	}
}
