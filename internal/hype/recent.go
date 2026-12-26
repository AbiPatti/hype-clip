package hype

import (
	"cmp"
	"slices"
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

// Word is something several recent messages had in common.
type Word struct {
	Text    string
	Count   int    // messages containing it
	EmoteID string // empty for an ordinary word
}

// filler is too common to say anything about a moment.
var filler = map[string]bool{
	"the": true, "and": true, "you": true, "for": true, "that": true, "this": true, "with": true,
	"are": true, "was": true, "but": true, "not": true, "have": true, "just": true, "its": true,
	"it's": true, "his": true, "her": true, "she": true, "they": true, "your": true, "from": true,
}

// words returns the words used in the most messages, most used first. Words from a single message
// are left out, and so are mentions, which are people's names.
func (r *recentChat) words(channel string, at time.Time, most int) []Word {
	counts := map[string]*Word{}
	for _, m := range r.msgs[channel] {
		if at.Sub(m.ReceivedAt) > r.window {
			continue
		}
		emotes := map[string]string{}
		for _, e := range m.Emotes {
			emotes[e.Name] = e.ID
		}
		seen := map[string]bool{}
		for _, w := range strings.Fields(m.Text) {
			id := emotes[w]
			if seen[w] || strings.HasPrefix(w, "@") || id == "" && (len(w) <= 2 || filler[strings.ToLower(w)]) {
				continue
			}
			seen[w] = true
			if counts[w] == nil {
				counts[w] = &Word{Text: w, EmoteID: id}
			}
			counts[w].Count++
		}
	}
	var out []Word
	for _, w := range counts {
		if w.Count > 1 {
			out = append(out, *w)
		}
	}
	slices.SortFunc(out, func(a, b Word) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), strings.Compare(a.Text, b.Text))
	})
	return out[:min(len(out), most)]
}

// top returns the most used word and how many messages had it, or "" if nothing was repeated much.
func (r *recentChat) top(channel string, at time.Time) (word string, n int) {
	if w := r.words(channel, at, 1); len(w) > 0 && w[0].Count > 2 {
		return w[0].Text, w[0].Count
	}
	return "", 0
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
