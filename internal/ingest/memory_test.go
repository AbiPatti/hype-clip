package ingest

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
)

// A full buffer must stay small enough to run beside everything else. The messages are longer than
// typical chat, and share no text, so this is an upper estimate.
func TestFullBufferMemory(t *testing.T) {
	heap := func() uint64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	before := heap()
	now := int64(start)
	b := connected()
	for i := range maxMessages {
		if i%1000 == 999 {
			now++
			b.Close(at(now))
		}
		id := fmt.Sprintf("%036d", i)
		b.Add(chat.Message{ID: id, ChannelID: id[26:], ChannelLogin: "c", UserID: id[25:], UserLogin: "viewer" + id[26:],
			UserName: "Viewer" + id[26:], Text: strings.Repeat("x", 100), Emotes: []chat.Emote{{ID: id[20:], Name: id[28:]}},
			SentAt: time.Unix(now, 0), ReceivedAt: time.Unix(now, 0)})
	}
	mb := float64(heap()-before) / (1 << 20)
	t.Logf("%d messages take %.0f MB", maxMessages, mb)
	if mb > 256 {
		t.Errorf("a full buffer takes %.0f MB, want at most 256", mb)
	}
	runtime.KeepAlive(b)
}
