package hype

import (
	"cmp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
	"github.com/AbiPatti/hype-clip/internal/score"
)

// recentChat keeps the last few seconds of text so a spike can show what people were saying.
type recentChat struct {
	window   time.Duration
	channels map[string]*channelChat
}

// channelChat counts words as messages come and go. Recounting the whole window every second was a
// third of this service's work under load.
type channelChat struct {
	window time.Duration
	msgs   []recentMessage // oldest first
	counts map[string]*Word
}

type recentMessage struct {
	chat.Message
	words []string // those counted, each once
}

func newRecent(seconds int) *recentChat {
	return &recentChat{window: time.Duration(seconds) * time.Second, channels: map[string]*channelChat{}}
}

// addAll adds what was said in each sample's channel and returns the words that now describe it.
// Channels don't affect each other, so they are shared out over the processor's cores.
func (r *recentChat) addAll(samples []score.Sample, said map[string][]chat.Message) map[string][]Word {
	words := make([][]Word, len(samples))
	chats := make([]*channelChat, len(samples))
	for i, x := range samples {
		chats[i] = r.channel(x.Channel)
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), len(samples)) {
		wg.Go(func() {
			for i := int(next.Add(1)) - 1; i < len(samples); i = int(next.Add(1)) - 1 {
				for _, m := range said[samples[i].Channel] {
					chats[i].add(m)
				}
				words[i] = chats[i].words(samples[i].At, maxWords)
			}
		})
	}
	wg.Wait()
	out := make(map[string][]Word, len(samples))
	for i, x := range samples {
		out[x.Channel] = words[i]
	}
	return out
}

func (r *recentChat) channel(name string) *channelChat {
	c := r.channels[name]
	if c == nil {
		c = &channelChat{window: r.window, counts: map[string]*Word{}}
		r.channels[name] = c
	}
	return c
}

func (c *channelChat) add(m chat.Message) {
	c.expire(m.ReceivedAt.Add(-c.window))
	words := distinctWords(m)
	for i, w := range words {
		if c.counts[w.Text] == nil {
			c.counts[w.Text] = &words[i]
		}
		c.counts[w.Text].Count++
	}
	kept := recentMessage{Message: m, words: make([]string, len(words))}
	for i, w := range words {
		kept.words[i] = w.Text
	}
	c.msgs = append(c.msgs, kept)
}

// expire forgets messages received before a time.
func (c *channelChat) expire(before time.Time) {
	for len(c.msgs) > 0 && c.msgs[0].ReceivedAt.Before(before) {
		for _, w := range c.msgs[0].words {
			if c.counts[w].Count--; c.counts[w].Count == 0 {
				delete(c.counts, w)
			}
		}
		c.msgs[0] = recentMessage{} // release the text before the slice moves on
		c.msgs = c.msgs[1:]
	}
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

// distinctWords returns the words of a message that may describe a moment, with their counts at zero.
// Mentions are left out because they are people's names.
func distinctWords(m chat.Message) []Word {
	var out []Word
	for _, w := range strings.Fields(m.Text) {
		id := ""
		for _, e := range m.Emotes {
			if e.Name == w {
				id = e.ID
			}
		}
		if strings.HasPrefix(w, "@") || id == "" && (len(w) <= 2 || filler[strings.ToLower(w)]) ||
			slices.ContainsFunc(out, func(x Word) bool { return x.Text == w }) {
			continue
		}
		out = append(out, Word{Text: w, EmoteID: id})
	}
	return out
}

// words returns the words used in the most messages, most used first. Words from a single message
// are left out.
func (c *channelChat) words(at time.Time, most int) []Word {
	c.expire(at.Add(-c.window))
	var out []Word
	for _, w := range c.counts {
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
func top(words []Word) (word string, n int) {
	if len(words) > 0 && words[0].Count > 2 {
		return words[0].Text, words[0].Count
	}
	return "", 0
}

// firstSince returns the earliest remembered message received at or after a time.
func (r *recentChat) firstSince(channel string, at time.Time) chat.Message {
	if c := r.channels[channel]; c != nil {
		for _, m := range c.msgs {
			if !m.ReceivedAt.Before(at) {
				return m.Message
			}
		}
	}
	return chat.Message{}
}
