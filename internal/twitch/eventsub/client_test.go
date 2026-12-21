package eventsub

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/AbiPatti/hype-clip/internal/chat"
)

func welcome(sessionID string) string {
	return fmt.Sprintf(`{"metadata":{"message_id":"w-%s","message_type":"session_welcome","message_timestamp":"2026-01-01T00:00:00Z"},
		"payload":{"session":{"id":%q,"status":"connected","keepalive_timeout_seconds":10}}}`, sessionID, sessionID)
}

func chatNotification(id, text string) string {
	return fmt.Sprintf(`{"metadata":{"message_id":%q,"message_type":"notification","message_timestamp":"2026-01-01T00:00:01.5Z","subscription_type":"channel.chat.message"},
		"payload":{"event":{"broadcaster_user_id":"1","broadcaster_user_login":"streamer","chatter_user_id":"2","chatter_user_login":"viewer",
		"chatter_user_name":"Viewer","message_id":"m-%s","color":"#FF0000","message":{"text":%q,
		"fragments":[{"type":"text","text":"nice "},{"type":"emote","text":"PogChamp","emote":{"id":"305954156"}}]}}}}`, id, id, text)
}

func reconnect(url string) string {
	return fmt.Sprintf(`{"metadata":{"message_id":"r1","message_type":"session_reconnect","message_timestamp":"2026-01-01T00:00:02Z"},
		"payload":{"session":{"id":"s1","status":"reconnecting","reconnect_url":%q}}}`, url)
}

// fakeTwitch accepts one WebSocket per request, sends the scripted messages, then holds the
// connection open until the client goes away.
func fakeTwitch(t *testing.T, script func() []string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		defer conn.CloseNow()
		for _, msg := range script() {
			if err := conn.Write(r.Context(), websocket.MessageText, []byte(msg)); err != nil {
				return
			}
		}
		_, _, _ = conn.Read(r.Context())
	}))
	t.Cleanup(srv.Close)
	return srv
}

func wsURL(srv *httptest.Server) string { return "ws" + strings.TrimPrefix(srv.URL, "http") }

func TestClientDeliversDedupesAndFollowsReconnect(t *testing.T) {
	second := fakeTwitch(t, func() []string {
		return []string{welcome("s2"), chatNotification("n2", "after reconnect")}
	})
	first := fakeTwitch(t, func() []string {
		return []string{
			welcome("s1"),
			chatNotification("n1", "hello"),
			chatNotification("n1", "hello"), // redelivery, must be dropped
			reconnect(wsURL(second)),
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var (
		mu         sync.Mutex
		got        []chat.Message
		subscribed []string
	)
	c := &Client{
		URL: wsURL(first),
		Subscribe: func(_ context.Context, sessionID string) error {
			mu.Lock()
			defer mu.Unlock()
			subscribed = append(subscribed, sessionID)
			return nil
		},
		OnChat: func(m chat.Message) {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, m)
			if len(got) == 2 {
				cancel()
			}
		},
	}
	_ = c.Run(ctx)

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("got %d messages, want 2: %+v", len(got), got)
	}
	if got[0].Text != "hello" || got[1].Text != "after reconnect" {
		t.Errorf("unexpected texts: %q, %q", got[0].Text, got[1].Text)
	}
	if len(subscribed) != 1 || subscribed[0] != "s1" {
		t.Errorf("Subscribe calls = %v, want only [s1] (subscriptions carry over on reconnect)", subscribed)
	}

	m := got[0]
	if len(m.Emotes) != 1 || m.Emotes[0].Name != "PogChamp" {
		t.Errorf("emotes = %+v, want one PogChamp", m.Emotes)
	}
	if want := time.Date(2026, 1, 1, 0, 0, 1, 5e8, time.UTC); !m.SentAt.Equal(want) {
		t.Errorf("SentAt = %v, want %v", m.SentAt, want)
	}
}

func TestDedupEvictsOldest(t *testing.T) {
	d := newDedup(2)
	for _, id := range []string{"a", "b"} {
		if !d.add(id) {
			t.Fatalf("%s should be new", id)
		}
	}
	if d.add("a") {
		t.Fatal("a should be a duplicate")
	}
	d.add("c") // evicts a
	if !d.add("a") {
		t.Fatal("a should have been evicted and count as new again")
	}
}

// The old server only gets a message through if the client keeps reading it while the new
// server is still holding back its welcome.
func TestHandoffKeepsReadingOldSocket(t *testing.T) {
	dialed, delivered := make(chan struct{}), make(chan struct{})
	second := fakeTwitch(t, func() []string {
		close(dialed)
		select {
		case <-delivered:
		case <-time.After(3 * time.Second):
		}
		return []string{welcome("s2"), chatNotification("n2", "after")}
	})
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		send := func(s string) { _ = conn.Write(r.Context(), websocket.MessageText, []byte(s)) }
		send(welcome("s1"))
		send(reconnect(wsURL(second)))
		select {
		case <-dialed:
		case <-r.Context().Done():
			return
		}
		send(chatNotification("n1", "during"))
		_, _, _ = conn.Read(r.Context())
	}))
	t.Cleanup(first.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var got []string
	c := &Client{
		URL:       wsURL(first),
		Subscribe: func(context.Context, string) error { return nil },
		OnChat: func(m chat.Message) {
			got = append(got, m.Text)
			switch m.Text {
			case "during":
				close(delivered)
			case "after":
				cancel()
			}
		},
	}
	_ = c.Run(ctx)
	if strings.Join(got, ",") != "during,after" {
		t.Fatalf("got %v, want [during after]", got)
	}
}

func TestSilentConnectionIsReplaced(t *testing.T) {
	srv := fakeTwitch(t, func() []string {
		return []string{strings.Replace(welcome("s"), `"keepalive_timeout_seconds":10`, `"keepalive_timeout_seconds":1`, 1)}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sessions := 0
	c := &Client{
		URL:   wsURL(srv),
		grace: 10 * time.Millisecond,
		Subscribe: func(context.Context, string) error {
			if sessions++; sessions == 2 {
				cancel()
			}
			return nil
		},
	}
	_ = c.Run(ctx)
	if sessions != 2 {
		t.Fatalf("got %d sessions, want 2", sessions)
	}
}
