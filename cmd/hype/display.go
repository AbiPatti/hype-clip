package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/AbiPatti/hype-clip/internal/hype"
	"github.com/AbiPatti/hype-clip/internal/score"
)

func printSpike(s hype.Spike) {
	top := ""
	if s.TopWord != "" {
		top = fmt.Sprintf("%q x%d", s.TopWord, s.TopCount)
	}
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

func (b *scoreboard) draw(samples []score.Sample, now time.Time) {
	const width = 20 // keeps a whole line within 80 columns
	// With wrapping off, a line in a narrow window is cut short instead of taking two rows, which
	// clear wouldn't know to erase.
	fmt.Print("\x1b[?7l")
	defer fmt.Print("\x1b[?7h")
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
		if late := now.Sub(s.At); late > 3*time.Second {
			note = fmt.Sprintf("  no data %.0fs", late.Seconds())
		}
		fmt.Printf("%-16s %s%s\x1b[2m%s\x1b[0m %5.1f  %5.1f/s (normal %.1f)%s\n", s.Channel, color,
			strings.Repeat("█", fill), strings.Repeat("░", width-fill), s.Score, s.Rate, s.Normal, note)
		b.lines++
	}
}
