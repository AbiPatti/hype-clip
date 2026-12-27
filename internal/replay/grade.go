package replay

import (
	"cmp"
	"math"
	"math/rand/v2"
	"slices"
	"time"
)

const (
	// Where a clip made at a spike starts and ends, relative to the spike. Same as internal/clipper.
	lead = 25 * time.Second
	tail = 5 * time.Second

	// perHour is how many moments of an hour count as highlights. Without a limit, a random guess on
	// a big channel is nearly always right, because viewers clip almost everything.
	perHour = 10
)

// Moment is a stretch of stream that viewers clipped.
type Moment struct {
	Clips    []ViewerClip
	Clippers int // different people
	Views    int // of all its clips together
}

// overlaps reports whether two clips show mostly the same video: at least half of the shorter one.
func overlaps(aStart, aEnd, bStart, bEnd time.Time) bool {
	start, end := aStart, aEnd
	if bStart.After(start) {
		start = bStart
	}
	if bEnd.Before(end) {
		end = bEnd
	}
	return end.Sub(start) > 0 && 2*end.Sub(start) >= min(aEnd.Sub(aStart), bEnd.Sub(bStart))
}

// Moments groups clips of the same thing. The clip that agrees with the most people's clips forms the
// first moment and takes all of those with it, then the next, so one event can't count twice.
func Moments(clips []ViewerClip) []Moment {
	left := slices.Clone(clips)
	var out []Moment
	for len(left) > 0 {
		var best Moment
		for _, c := range left {
			var m Moment
			people := map[string]bool{}
			for _, o := range left {
				if overlaps(c.Start, c.End, o.Start, o.End) {
					m.Clips = append(m.Clips, o)
					m.Views += o.Views
					people[o.Creator] = true
				}
			}
			if m.Clippers = len(people); m.Clippers > best.Clippers {
				best = m
			}
		}
		taken := map[string]bool{}
		for _, c := range best.Clips {
			taken[c.ID] = true
		}
		left = slices.DeleteFunc(left, func(c ViewerClip) bool { return taken[c.ID] })
		out = append(out, best)
	}
	return out
}

// Highlights are the moments worth picking: the ones most people clipped, at most perHour for each
// hour of stream. On a small channel that can be a single person's clip.
func Highlights(clips []ViewerClip, length time.Duration) []Moment {
	m := Moments(clips)
	slices.SortStableFunc(m, func(a, b Moment) int {
		return cmp.Or(cmp.Compare(b.Clippers, a.Clippers), cmp.Compare(b.Views, a.Views))
	})
	return m[:min(len(m), int(math.Ceil(perHour*length.Hours())))]
}

// Grade compares picks with highlights.
type Grade struct {
	Picks   int
	Good    int // picks that show a highlight
	Moments int // highlights there were
	Caught  int // highlights a pick shows
}

func (g Grade) Add(o Grade) Grade {
	return Grade{g.Picks + o.Picks, g.Good + o.Good, g.Moments + o.Moments, g.Caught + o.Caught}
}

// Precision is the share of picks that were highlights.
func (g Grade) Precision() float64 { return ratio(g.Good, g.Picks) }

// Recall is the share of highlights that were picked.
func (g Grade) Recall() float64 { return ratio(g.Caught, g.Moments) }

// F2 combines both into one number that counts recall double, because a missed moment is gone for
// good while a dull clip can be deleted.
func (g Grade) F2() float64 {
	p, r := g.Precision(), g.Recall()
	if p+r == 0 {
		return 0
	}
	return 5 * p * r / (4*p + r)
}

func ratio(part, whole int) float64 {
	if whole == 0 {
		return 0
	}
	return float64(part) / float64(whole)
}

// Judge grades picks, given as the Unix second of each spike.
func Judge(picks []int64, moments []Moment) Grade {
	g := Grade{Picks: len(picks)}
	good := make([]bool, len(picks))
	for _, m := range moments {
		caught := false
		for i, p := range picks {
			at := time.Unix(p, 0)
			if slices.ContainsFunc(m.Clips, func(c ViewerClip) bool {
				return overlaps(at.Add(-lead), at.Add(tail), c.Start, c.End)
			}) {
				good[i], caught = true, true
			}
		}
		g.Moments++
		if caught {
			g.Caught++
		}
	}
	for _, ok := range good {
		if ok {
			g.Good++
		}
	}
	return g
}

// Blind returns n random picks from [first, last), at least gap seconds apart like real ones. It
// returns fewer if they don't fit.
func Blind(rng *rand.Rand, n int, first, last, gap int64) []int64 {
	var out []int64
	for tries := 0; len(out) < n && tries < 200*n; tries++ {
		p := first + rng.Int64N(max(1, last-first))
		if !slices.ContainsFunc(out, func(o int64) bool { return max(p-o, o-p) < gap }) {
			out = append(out, p)
		}
	}
	return out
}
