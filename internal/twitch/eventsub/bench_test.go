package eventsub

import (
	"encoding/json"
	"testing"

	"github.com/AbiPatti/hype-clip/internal/chat"
)

// BenchmarkReadMessage is the work ingest does per chat message, apart from the network: decode it,
// check for a repeat, and normalize it.
func BenchmarkReadMessage(b *testing.B) {
	raw := []byte(`{"metadata":{"message_id":"befa7b53-d79d-478f-86b9-120f112b044e","message_type":"notification",
"message_timestamp":"2026-12-26T10:11:12.464757833Z","subscription_type":"channel.chat.message","subscription_version":"1"},
"payload":{"subscription":{"id":"f1c2a387-161a-49f9-a165-0f21d7a4e1c4","status":"enabled","type":"channel.chat.message","version":"1","cost":0,
"condition":{"broadcaster_user_id":"1337","user_id":"9001"},"transport":{"method":"websocket","session_id":"AgoQHR3s6Mb4T8GFB1l3DlPfiRIGY2VsbC1h"},
"created_at":"2026-12-26T10:00:00.634234626Z"},
"event":{"broadcaster_user_id":"1337","broadcaster_user_login":"streamer","broadcaster_user_name":"Streamer","chatter_user_id":"4145994",
"chatter_user_login":"viewer32","chatter_user_name":"viewer32","message_id":"cc106a89-1814-919d-454c-f4f2f970aae7",
"message":{"text":"no way he hit that Kappa","fragments":[{"type":"text","text":"no way he hit that ","cheermote":null,"emote":null,"mention":null},
{"type":"emote","text":"Kappa","cheermote":null,"emote":{"id":"25","emote_set_id":"0","owner_id":"0","format":["static"]},"mention":null}]},
"color":"#00FF7F","badges":[{"set_id":"subscriber","id":"12","info":"16"}],"message_type":"text","cheer":null,"reply":null}}}`)
	got := 0
	c := &Client{OnChat: func(chat.Message) { got++ }}
	seen := newDedup(4096)
	b.ReportAllocs()
	for b.Loop() {
		var env envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			b.Fatal(err)
		}
		seen.add(env.Metadata.MessageID)
		c.handleNotification(&env)
	}
	if got != b.N {
		b.Fatalf("read %d of %d", got, b.N)
	}
}
