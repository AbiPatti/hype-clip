package replay

import (
	"context"
	"runtime"
	"slices"
	"sync"

	"github.com/AbiPatti/hype-clip/internal/score"
)

// Case is one channel to grade settings on.
type Case struct {
	*Channel
	Moments []Moment
}

// Trial is one set of settings and its grade on each case.
type Trial struct {
	Config score.Config
	Grades []Grade
}

// Total adds up the grades, leaving out one case (-1 for none).
func (t Trial) Total(without int) Grade {
	var sum Grade
	for i, g := range t.Grades {
		if i != without {
			sum = sum.Add(g)
		}
	}
	return sum
}

// Grid lists the settings to try. Scores are the settings that change scores, which are slow to
// recompute. Rules only change which scores count.
type Grid struct {
	Scores []score.Config
	Rules  func(score.Config) []score.Config
	// Rescore, if set, replaces each score, to grade a different idea under the same rules.
	Rescore func(*score.Sample)
}

// Tuning covers the settings worth trying. Hold and Window stay short because each second they add
// is a second later on the dashboard.
func Tuning() Grid {
	g := Grid{Rules: func(c score.Config) []score.Config {
		var out []score.Config
		for c.Threshold = 1.5; c.Threshold <= 15; c.Threshold += 0.25 {
			for _, c.Hold = range []int{1, 2} {
				for _, c.MinChatters = range []int{5, 8, 12} {
					for _, c.Cooldown = range []int{60, 120} {
						out = append(out, c)
					}
				}
			}
		}
		return out
	}}
	c := score.DefaultConfig()
	for _, c.Window = range []int{5, 8} {
		for _, c.Baseline = range []int{180, 300, 600} {
			for _, c.EmoteWeight = range []float64{0, 0.5} {
				for _, c.SizeCredit = range []float64{0, 0.25, 0.5} {
					g.Scores = append(g.Scores, c)
				}
			}
		}
	}
	return g
}

// Busy is the simple rule to beat: chat is some number of times faster than normal.
func Busy() Grid {
	g := Tuning()
	g.Scores = slices.DeleteFunc(g.Scores, func(c score.Config) bool { return c.EmoteWeight != 0 || c.SizeCredit != 0 })
	g.Rescore = func(s *score.Sample) {
		s.Score = 0
		if s.Normal > 0 {
			s.Score = s.Rate / s.Normal
		}
	}
	return g
}

// Picks applies a config's rules to samples scored earlier.
func Picks(samples []score.Sample, cfg score.Config) []int64 {
	var st score.State
	var out []int64
	for _, s := range samples {
		// Judge writes to the sample, so it gets a copy.
		cfg.Judge(&s, &st, s.At.Unix())
		if s.Spike {
			out = append(out, s.At.Unix())
		}
	}
	return out
}

// Try grades every combination in the grid on every case, using all cores.
func Try(ctx context.Context, cases []Case, grid Grid) ([]Trial, error) {
	perScore := make([][]Trial, len(grid.Scores))
	for i, sc := range grid.Scores {
		for _, cfg := range grid.Rules(sc) {
			perScore[i] = append(perScore[i], Trial{Config: cfg, Grades: make([]Grade, len(cases))})
		}
	}

	type job struct{ score, kase int }
	jobs := make(chan job)
	errs := make(chan error, 1)
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for j := range jobs {
				if ctx.Err() != nil {
					continue
				}
				sc, c := grid.Scores[j.score], cases[j.kase]
				samples, err := c.Score(ctx, sc, score.NewMemoryStore(sc.History()))
				if err != nil {
					select {
					case errs <- err:
					default:
					}
					continue
				}
				if grid.Rescore != nil {
					for i := range samples {
						grid.Rescore(&samples[i])
					}
				}
				for i := range perScore[j.score] {
					t := &perScore[j.score][i]
					t.Grades[j.kase] = Judge(Picks(samples, t.Config), c.Moments)
				}
			}
		})
	}
	for s := range grid.Scores {
		for k := range cases {
			jobs <- job{s, k}
		}
	}
	close(jobs)
	wg.Wait()
	select {
	case err := <-errs:
		return nil, err
	default:
	}
	return slices.Concat(perScore...), ctx.Err()
}

// Budget is the most clips per hour any one channel may get. Without it, tuning finds the trick of
// clipping nonstop, which catches everything and is useless.
const Budget = 15

// busiest is the highest number of picks per hour on any case but one.
func (t Trial) busiest(cases []Case, without int) float64 {
	most := 0.0
	for i, g := range t.Grades {
		if i != without {
			most = max(most, float64(g.Picks)/cases[i].Length().Hours())
		}
	}
	return most
}

// Best returns the trial with the highest F2 that stays within Budget, judged without one case (-1 to
// use all). If none does, it returns the one closest to it.
func Best(trials []Trial, cases []Case, without int) Trial {
	type rank struct{ over, f2 float64 }
	of := func(t Trial) rank {
		return rank{max(0, t.busiest(cases, without)-Budget), t.Total(without).F2()}
	}
	best, top := trials[0], of(trials[0])
	for _, t := range trials[1:] {
		if r := of(t); r.over < top.over || r.over == top.over && r.f2 > top.f2 {
			best, top = t, r
		}
	}
	return best
}

// HeldOut returns, for each case, the trial that was best on all the others. Its grade on that case
// is the fair estimate for a channel nobody tuned on: the best of many trials is partly luck.
func HeldOut(trials []Trial, cases []Case) []Trial {
	out := make([]Trial, len(cases))
	for i := range cases {
		out[i] = Best(trials, cases, i)
	}
	return out
}
