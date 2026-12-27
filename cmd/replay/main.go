// Command replay runs all recorded chat through the scoring engine at full speed and grades what it
// picks against the moments viewers clipped.
//
//	go run ./cmd/replay -fetch   # once after recording: save the viewers' clips
//	go run ./cmd/replay          # replay, time it and grade the current settings
//	go run ./cmd/replay -list    # also list every pick and every missed highlight
//	go run ./cmd/replay -tune    # search for better settings
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/AbiPatti/hype-clip/internal/config"
	"github.com/AbiPatti/hype-clip/internal/emotes"
	"github.com/AbiPatti/hype-clip/internal/live"
	"github.com/AbiPatti/hype-clip/internal/replay"
	"github.com/AbiPatti/hype-clip/internal/score"
)

// redisDB keeps a replay away from live counts, which are in database 0.
const redisDB = 14

func main() {
	channels := flag.String("channels", "", "comma-separated channel logins (default: all recorded)")
	threshold := flag.Float64("threshold", score.DefaultConfig().Threshold, "score that counts as hype")
	fetch := flag.Bool("fetch", false, "ask Twitch for viewers' clips of the recordings, save them and exit")
	list := flag.Bool("list", false, "list every pick and every missed highlight")
	tune := flag.Bool("tune", false, "try thousands of settings and show the best")
	useRedis := flag.Bool("redis", false, "count in Redis, as the live service does, instead of in memory")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	err := check(*fetch, *tune, *threshold)
	var cfg config.Config
	if err == nil {
		cfg, err = config.Load()
	}
	if err == nil {
		names := live.ParseLogins(*channels)
		sc := score.DefaultConfig()
		sc.Threshold = *threshold
		switch {
		case *fetch:
			err = runFetch(ctx, cfg, names)
		case *tune:
			err = runTune(ctx, cfg, names)
		default:
			err = runReplay(ctx, cfg, names, sc, *useRedis, *list)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "replay failed:", err)
		os.Exit(1)
	}
}

// check rejects flags that would be silently ignored.
func check(fetch, tune bool, threshold float64) error {
	if flag.NArg() > 0 {
		return fmt.Errorf("unexpected %q", flag.Arg(0))
	}
	if threshold <= 0 {
		return errors.New("-threshold must be above 0")
	}
	var bad error
	flag.Visit(func(f *flag.Flag) {
		if (fetch || tune) && f.Name != "channels" && f.Name != "fetch" && f.Name != "tune" || fetch && tune {
			bad = errors.New("-fetch and -tune run alone; only -channels can be added")
		}
	})
	return bad
}

func runFetch(ctx context.Context, cfg config.Config, names []string) error {
	chans, err := replay.Load(ctx, cfg.DataDir, names, nil)
	if err != nil {
		return err
	}
	helix, _, err := live.Login(cfg)
	if err != nil {
		return err
	}
	// Twitch allows 800 requests a minute. A clipper running on the same login needs some of them.
	pace := time.NewTicker(100 * time.Millisecond)
	defer pace.Stop()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 15 * time.Second
	helix.HTTP = &http.Client{Transport: paced{pace.C, transport}}

	labels, err := replay.LoadLabels(cfg.DataDir)
	if errors.Is(err, replay.ErrNoLabels) {
		labels, err = replay.NewLabels(), nil
	}
	if err != nil {
		return err
	}

	fmt.Println("Asking Twitch for viewers' clips. It returns a different part of the list each time, so this asks up to 3 times and takes a minute or two.")
	for round := 1; round <= 3; round++ {
		before := labels.Count()
		var wg sync.WaitGroup
		errs := make([]error, len(chans))
		unplaced := make([]int, len(chans))
		for i, c := range chans {
			wg.Go(func() {
				if !labels.HasEmotes(c.Name) {
					set, err := emotes.Load(ctx, c.ID)
					if err != nil {
						// Saving a partial set would make every later replay quietly wrong.
						errs[i] = fmt.Errorf("emotes of %s: %w", c.Name, err)
						return
					}
					labels.SetEmotes(c.Name, set)
				}
				unplaced[i], errs[i] = labels.Fetch(ctx, helix, c)
			})
		}
		wg.Wait()
		if err := labels.Save(cfg.DataDir); err != nil {
			return err
		}
		if err := errors.Join(errs...); err != nil {
			return err
		}
		lost := 0
		for _, n := range unplaced {
			lost += n
		}
		found := labels.Count() - before
		fmt.Printf("round %d: %d new, %d in total, %d can't be placed because the broadcast is gone\n", round, found, labels.Count(), lost)
		if found*200 <= labels.Count() {
			break
		}
	}
	return nil
}

// paced sends one request per tick, however many goroutines are asking.
type paced struct {
	tick <-chan time.Time
	next http.RoundTripper
}

func (p paced) RoundTrip(r *http.Request) (*http.Response, error) {
	select {
	case <-p.tick:
		return p.next.RoundTrip(r)
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
}

// load returns the recordings as cases to grade. Highlights depend on who clipped several channels, so
// they are worked out from all saved clips even when only some channels are replayed.
func load(ctx context.Context, cfg config.Config, names []string) ([]replay.Case, error) {
	labels, err := replay.LoadLabels(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	chans, err := replay.Load(ctx, cfg.DataDir, names, labels.Emotes)
	if err != nil {
		return nil, err
	}
	viewers := labels.Viewers()
	var cases []replay.Case
	for _, c := range chans {
		if !labels.HasEmotes(c.Name) {
			return nil, fmt.Errorf("%s was recorded after the last -fetch; run: go run ./cmd/replay -fetch", c.Name)
		}
		cases = append(cases, replay.Case{Channel: c, Moments: replay.Highlights(viewers[c.Name], c.Length())})
	}
	if len(cases) == 0 {
		return nil, errors.New("the recordings are empty")
	}
	return cases, nil
}

func runReplay(ctx context.Context, cfg config.Config, names []string, sc score.Config, useRedis, list bool) error {
	begin := time.Now()
	store := func() score.Store { return score.NewMemoryStore(sc.History()) }
	where := "in memory"
	if useRedis {
		rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr, DB: redisDB})
		defer rdb.Close()
		// Counts left from an earlier replay would be read as history.
		if err := rdb.FlushDB(ctx).Err(); err != nil {
			return fmt.Errorf("no Redis at %s (start it with: docker compose -f deploy/compose.yaml up -d): %w", cfg.RedisAddr, err)
		}
		defer rdb.FlushDB(context.WithoutCancel(ctx))
		store = func() score.Store { return score.NewRedisStore(rdb, sc.History()) }
		where = "through Redis"
	}

	cases, err := load(ctx, cfg, names)
	if err != nil {
		return err
	}
	picks := make([][]int64, len(cases))
	errs := make([]error, len(cases))
	var wg sync.WaitGroup
	for i, c := range cases {
		wg.Go(func() {
			samples, err := c.Score(ctx, sc, store())
			picks[i], errs[i] = replay.Picks(samples, sc), err
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return err
	}
	took := time.Since(begin)

	var length time.Duration
	var messages int
	var total, blind replay.Grade
	fmt.Printf("%-16s%7s%8s%13s%13s%9s\n", "channel", "hours", "picks", "highlights", "caught", "missed")
	for i, c := range cases {
		g := replay.Judge(picks[i], c.Moments)
		total, blind = total.Add(g), blind.Add(guess(c, g.Picks, sc))
		length += c.Length()
		messages += c.Messages
		fmt.Printf("%-16s%7.1f%8d%13d%13d%9d\n", c.Name, c.Length().Hours(), g.Picks, g.Moments, g.Caught, g.Moments-g.Caught)
	}
	fmt.Println()
	printGrade("HypeClip", total)
	printGrade("random picks", blind)
	if list {
		for i, c := range cases {
			printList(c, picks[i])
		}
	}
	fmt.Printf("\nReplayed %.1f hours of chat (%d messages) %s in %.2f s, reading the files included.\n",
		length.Hours(), messages, where, took.Seconds())
	return nil
}

// guess grades n random picks, averaged over many tries by adding them all up.
func guess(c replay.Case, n int, sc score.Config) replay.Grade {
	rng := rand.New(rand.NewPCG(1, 2)) // fixed, so the same replay prints the same numbers
	var sum replay.Grade
	for range 100 {
		sum = sum.Add(replay.Judge(replay.Blind(rng, n, c.First, c.Last, int64(sc.Cooldown)), c.Moments))
	}
	return sum
}

func printGrade(name string, g replay.Grade) {
	fmt.Printf("%-30s caught %3.0f%% of highlights (recall), %3.0f%% of picks were highlights (precision), F2 %.2f\n",
		name, 100*g.Recall(), 100*g.Precision(), g.F2())
}

func printList(c replay.Case, picks []int64) {
	fmt.Printf("\n%s\n", c.Name)
	for _, p := range picks {
		note := "not a highlight"
		for _, m := range c.Moments {
			if replay.Judge([]int64{p}, []replay.Moment{m}).Good > 0 {
				note = describe(m)
				break
			}
		}
		fmt.Printf("  pick    %s  %s\n", time.Unix(p, 0).Format("Jan 02 15:04:05"), note)
	}
	for _, m := range c.Moments {
		if replay.Judge(picks, []replay.Moment{m}).Caught == 0 {
			fmt.Printf("  MISSED  %s  %s\n", m.Clips[0].End.Local().Format("Jan 02 15:04:05"), describe(m))
		}
	}
}

func describe(m replay.Moment) string {
	top := m.Clips[0]
	for _, c := range m.Clips {
		if c.Views > top.Views {
			top = c
		}
	}
	return fmt.Sprintf("clipped by %d, %d views: %q %s", m.Clippers, m.Views, top.Title, top.URL)
}

func runTune(ctx context.Context, cfg config.Config, names []string) error {
	cases, err := load(ctx, cfg, names)
	if err != nil {
		return err
	}
	if len(cases) < 2 {
		return errors.New("tuning needs at least 2 channels, to test on one it didn't see")
	}
	grade := func(sc score.Config) (g replay.Grade, err error) {
		t, err := replay.Try(ctx, cases, replay.Grid{Scores: []score.Config{sc}, Rules: func(c score.Config) []score.Config { return []score.Config{c} }})
		if err == nil {
			g = t[0].Total(-1)
		}
		return g, err
	}
	now, err := grade(score.DefaultConfig())
	if err != nil {
		return err
	}
	trials, err := replay.Try(ctx, cases, replay.Tuning())
	if err != nil {
		return err
	}
	busy, err := replay.Try(ctx, cases, replay.Busy())
	if err != nil {
		return err
	}
	best := replay.Best(trials, cases, -1)

	fmt.Printf("Tried %d settings on %d channels, allowing at most %d clips per hour on any of them.\n\n", len(trials), len(cases), replay.Budget)
	printGrade("current settings", now)
	printGrade("best settings", best.Total(-1))
	fmt.Println("\nThe best of many trials is partly luck. So for each channel, tuned on the others only:")
	var ours, theirs, blind replay.Grade
	ourTrials, busyTrials := replay.HeldOut(trials, cases), replay.HeldOut(busy, cases)
	for i, c := range cases {
		g := ourTrials[i].Grades[i]
		ours, theirs = ours.Add(g), theirs.Add(busyTrials[i].Grades[i])
		blind = blind.Add(guess(c, g.Picks, ourTrials[i].Config))
	}
	printGrade("HypeClip", ours)
	printGrade(`simple "chat got busy" rule`, theirs)
	printGrade("random picks", blind)

	b := best.Config
	fmt.Printf("\nBest: Window %d, Baseline %d, Threshold %g, Hold %d, MinChatters %d, Cooldown %d, EmoteWeight %g, SizeCredit %g\n",
		b.Window, b.Baseline, b.Threshold, b.Hold, b.MinChatters, b.Cooldown, b.EmoteWeight, b.SizeCredit)
	fmt.Println("To use them, change DefaultConfig in internal/score/score.go.")
	return nil
}
