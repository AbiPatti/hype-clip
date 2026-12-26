package hype

import (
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

// top returns the word used in the most messages, or "" if nothing was repeated much, and
// how many messages had it.
func (r *recentChat) top(channel string, at time.Time) (word string, n int) {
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
	best, most := "", 2
	for w, c := range counts {
		if c > most || c == most && best != "" && w < best {
			best, most = w, c
		}
	}
	if best == "" {
		return "", 0
	}
	return best, most
}

// firstSince returns the earliest remembered message received at or after a time.
func (r *recentChat) firstSince(channel string, at time.Time) chat.Message {
	for _, m := range r.msgs[channel] {
		if !m.ReceivedAt.Before(at) {
			return m
		}
	}
	return chat.Message{}
}
