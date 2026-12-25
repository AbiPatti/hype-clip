package hype

import (
	"fmt"
	"strings"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
)

// recentChat keeps the last few seconds of text so a spike can show what people were saying.
type recentChat struct {
	window time.Duration
	msgs   map[string][]chat.Message
}

func newRecent(seconds int) *recentChat {
	return &recentChat{window: time.Duration(seconds) * time.Second, msgs: map[string][]chat.Message{}}
}

func (r *recentChat) add(m chat.Message) {
	list := r.msgs[m.ChannelLogin]
	for len(list) > 0 && m.ReceivedAt.Sub(list[0].ReceivedAt) > r.window {
		list = list[1:]
	}
	r.msgs[m.ChannelLogin] = append(list, m)
}

// top returns the word used in the most messages, or "" if nothing was repeated much.
func (r *recentChat) top(channel string, at time.Time) string {
	counts := map[string]int{}
	for _, m := range r.msgs[channel] {
		if at.Sub(m.ReceivedAt) > r.window {
			continue
		}
		seen := map[string]bool{}
		for _, w := range strings.Fields(m.Text) {
			if len(w) > 2 && !seen[w] {
				seen[w] = true
				counts[w]++
			}
		}
	}
	best, n := "", 2
	for w, c := range counts {
		if c > n || c == n && best != "" && w < best {
			best, n = w, c
		}
	}
	if best == "" {
		return ""
	}
	return fmt.Sprintf("%q x%d", best, n)
}
