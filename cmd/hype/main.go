// Command hype scores chat and reports spikes, live or from recordings.
//
//	go run ./cmd/hype -channels xqc,shroud
//	go run ./cmd/hype -recorded [-channels xqc]
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
	"github.com/AbiPatti/hype-clip/internal/config"
	"github.com/AbiPatti/hype-clip/internal/emotes"
	"github.com/AbiPatti/hype-clip/internal/live"
	"github.com/AbiPatti/hype-clip/internal/record"
	"github.com/AbiPatti/hype-clip/internal/score"
	"github.com/redis/go-redis/v9"
)

func main() {
	channels := flag.String("channels", "", "comma-separated channel logins (default with -recorded: all)")
	recorded := flag.Bool("recorded", false, "score saved chat from the data directory instead of live chat")
	memory := flag.Bool("memory", false, "keep live counts in this process instead of Redis (lost on exit)")
	threshold := flag.Float64("threshold", score.DefaultConfig().Threshold, "score that counts as hype")
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	sc := score.DefaultConfig()
	sc.Threshold = *threshold
	cfg, err := config.Load()
	if err == nil {
		if *recorded {
			err = runRecorded(ctx, log, cfg.DataDir, live.ParseLogins(*channels), sc)
		} else {
			err = runLive(ctx, log, cfg, live.ParseLogins(*channels), sc, *memory)
		}
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		log.Error("hype failed", "err", err)
		os.Exit(1)
	}
}

func runLive(ctx context.Context, log *slog.Logger, cfg config.Config, logins []string, sc score.Config, memory bool) error {
	if len(logins) == 0 {
		return errors.New("pass at least one channel, e.g. -channels xqc, or use -recorded")
	}
	var store score.Store = score.NewMemoryStore(sc.History())
	if !memory {
		rdb, err := openRedis(ctx, cfg.RedisAddr)
		if err != nil {
			return err
		}
		defer rdb.Close()
		store = score.NewRedisStore(rdb, sc.History())
	}

	src, err := live.Open(ctx, cfg, logins, log)
	if err != nil {
		return err
	}
	sets := map[string]emotes.Set{}
	for _, ch := range src.Channels() {
		sets[ch.Login] = loadEmotes(ctx, log, ch.Login, ch.ID)
	}

	msgs := make(chan chat.Message, 8192)
	errc := make(chan error, 1)
	go func() { errc <- src.Run(ctx, func(m chat.Message) { msgs <- m }) }()

	engine := score.NewEngine(sc, store)
	resumed, err := engine.Restore(ctx, logins, time.Now())
	if err != nil {
		return err
	}
	recent := newRecent(sc.Window)
	board := &scoreboard{threshold: sc.Threshold}
	fmt.Printf("Scoring %s. Each channel needs about a minute of chat first.\n", strings.Join(logins, ", "))
	if len(resumed) > 0 {
		fmt.Printf("Resumed from Redis, no warm-up needed: %s\n", strings.Join(resumed, ", "))
	}
	fmt.Println()

	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	storeDown := false
	for {
		select {
		case m := <-msgs:
			sets[m.ChannelLogin].Tag(&m)
			recent.add(m)
			engine.Observe(m)
		case now := <-tick.C:
			tickCtx, cancel := context.WithTimeout(ctx, tickTimeout)
			samples, err := engine.Tick(tickCtx, now)
			cancel()
			if ctx.Err() != nil {
				return nil
			}
			board.clear()
			if down := err != nil; down != storeDown {
				storeDown = down
				if down {
					log.Warn("Redis unavailable, scoring paused, still counting chat", "err", err)
				} else {
					log.Warn("Redis is back, scoring resumed")
				}
			}
			for _, s := range samples {
				if s.Spike {
					printSpike(s, recent.top(s.Channel, s.At))
				}
			}
			board.draw(samples)
		case err := <-errc:
			return err
		}
	}
}

// tickTimeout keeps a stuck Redis from holding up the chat queue.
const tickTimeout = 800 * time.Millisecond

// quiet stops the Redis library printing over the scoreboard. Its errors are returned to us anyway.
type quiet struct{}

func (quiet) Printf(context.Context, string, ...any) {}

func openRedis(ctx context.Context, addr string) (*redis.Client, error) {
	redis.SetLogger(quiet{})
	rdb := redis.NewClient(&redis.Options{Addr: addr, DialTimeout: tickTimeout, ContextTimeoutEnabled: true})
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		rdb.Close()
		return nil, fmt.Errorf("no Redis at %s (start it with: docker compose -f deploy/compose.yaml up -d, or pass -memory): %w", addr, err)
	}
	return rdb, nil
}

func runRecorded(ctx context.Context, log *slog.Logger, dir string, logins []string, sc score.Config) error {
	if len(logins) == 0 {
		logins = []string{"*"}
	}
	// Grouped by channel, then sorted by date.
	var files []string
	for _, login := range logins {
		found, err := filepath.Glob(filepath.Join(dir, login, "*.jsonl"))
		if err != nil {
			return err
		}
		if len(found) == 0 {
			if login == "*" {
				return fmt.Errorf("no recordings in %s; run cmd/record first", dir)
			}
			return fmt.Errorf("no recordings of %s in %s", login, dir)
		}
		files = append(files, found...)
	}

	engine := score.NewEngine(sc, score.NewMemoryStore(sc.History()))
	var (
		recent         *recentChat
		set            emotes.Set
		channel        string
		next           int64 // the next second to score
		messages       int
		spikes, scored int
	)
	summary := func() {
		if channel != "" {
			fmt.Printf("%s: %d messages, %d spikes in %.2f h scored\n\n", channel, messages, spikes, float64(scored)/3600)
		}
	}
	for _, path := range files {
		_, err := record.ReadFile(path, func(m chat.Message) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			sec := m.ReceivedAt.Unix()
			if m.ChannelLogin != channel {
				summary()
				channel, messages, spikes, scored = m.ChannelLogin, 0, 0, 0
				engine = score.NewEngine(sc, score.NewMemoryStore(sc.History()))
				recent = newRecent(sc.Window)
				set = loadEmotes(ctx, log, channel, m.ChannelID)
				next = sec
			}
			// Past a break nothing can fire, so skip the dead time instead of ticking through it.
			if sec-next > int64(sc.Break) {
				next = sec
			}
			for ; next <= sec; next++ {
				samples, err := engine.Tick(ctx, time.Unix(next, 0))
				if err != nil {
					return err
				}
				for _, s := range samples {
					if s.Ready {
						scored++
					}
					if s.Spike {
						spikes++
						printSpike(s, recent.top(s.Channel, s.At))
					}
				}
			}
			messages++
			set.Tag(&m)
			recent.add(m)
			engine.Observe(m)
			return nil
		})
		if err != nil {
			return err
		}
	}
	summary()
	return nil
}

func loadEmotes(ctx context.Context, log *slog.Logger, channel, id string) emotes.Set {
	set, err := emotes.Load(ctx, id)
	if err != nil {
		log.Warn("some emotes unavailable", "channel", channel, "err", err)
	}
	return set
}
