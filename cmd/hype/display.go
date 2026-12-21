package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
	"github.com/AbiPatti/hype-clip/internal/score"
)

func printSpike(s score.Sample, top string) {
	fmt.Printf("\x1b[1;35m▲ SPIKE\x1b[0m %s  \x1b[1m%-16s\x1b[0m score %5.1f  %5.1f/s (normal %.1f)  %3d people  %3.0f%% emotes  %s\n",
		s.At.Format("Jan 02 15:04:05"), s.Channel, s.Score, s.Rate, s.Normal, s.Chatters, s.EmoteShare*100, top)
}

// scoreboard redraws one line per channel in place, below the spikes already printed.
type scoreboard struct {
	threshold float64
	lines     int
}

func (b *scoreboard) clear() {
	if b.lines > 0 {
		fmt.Printf("\x1b[%dA\x1b[J", b.lines)
		b.lines = 0
	}
}

func (b *scoreboard) draw(samples []score.Sample) {
	const width = 30
	for _, s := range samples {
		// The bar is full at twice the threshold, so hype starts at the halfway mark.
		fill := min(width, int(s.Score/(2*b.threshold)*width))
		color, note := "\x1b[36m", ""
		if s.Score >= b.threshold {
			color = "\x1b[1;35m"
		}
		if !s.Ready {
			note = "  warming up"
		}
		fmt.Printf("%-16s %s%s\x1b[2m%s\x1b[0m %5.1f  %5.1f/s (normal %.1f)%s\n", s.Channel, color,
			strings.Repeat("█", fill), strings.Repeat("░", width-fill), s.Score, s.Rate, s.Normal, note)
		b.lines++
	}
}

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
