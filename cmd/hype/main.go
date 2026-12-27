// Command hype scores chat and reports spikes. It runs as a service fed by cmd/ingest and sends spikes to
// cmd/clipper, or scores recordings and exits.
//
//	go run ./cmd/hype
//	go run ./cmd/hype -recorded [-channels xqc]
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/AbiPatti/hype-clip/internal/bus"
	"github.com/AbiPatti/hype-clip/internal/chat"
	"github.com/AbiPatti/hype-clip/internal/config"
	"github.com/AbiPatti/hype-clip/internal/emotes"
	"github.com/AbiPatti/hype-clip/internal/hype"
	"github.com/AbiPatti/hype-clip/internal/live"
	"github.com/AbiPatti/hype-clip/internal/metrics"
	"github.com/AbiPatti/hype-clip/internal/record"
	"github.com/AbiPatti/hype-clip/internal/score"
	"github.com/AbiPatti/hype-clip/rpc/clipperpb"
	"github.com/AbiPatti/hype-clip/rpc/hypepb"
)

func main() {
	recorded := flag.Bool("recorded", false, "score saved chat from the data directory instead of running the service")
	channels := flag.String("channels", "", "with -recorded: comma-separated channel logins (default: all)")
	threshold := flag.Float64("threshold", score.DefaultConfig().Threshold, "score that counts as hype")
	memory := flag.Bool("memory", false, "keep counts in this process instead of Redis (lost on exit)")
	profile := flag.Bool("pprof", false, "serve CPU and memory profiles at /debug/pprof/")
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	sc := score.DefaultConfig()
	sc.Threshold = *threshold
	cfg, err := config.Load()
	switch {
	case err != nil:
	case *recorded && *profile:
		err = errors.New("-pprof only works with the running service, not with -recorded")
	case *recorded:
		err = runRecorded(ctx, log, cfg.DataDir, live.ParseLogins(*channels), sc)
	case *channels != "":
		err = fmt.Errorf("-channels only works with -recorded; for live chat run: go run ./cmd/ingest -channels %s", *channels)
	default:
		err = runService(ctx, cfg, sc, *memory, *profile)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		log.Error("hype failed", "err", err)
		os.Exit(1)
	}
}

func runService(ctx context.Context, cfg config.Config, sc score.Config, memory, profile bool) error {
	var store score.Store = score.NewMemoryStore(sc.History())
	var announce *bus.Publisher
	if memory {
		fmt.Println("Without Redis there is nothing to announce on, so the dashboard won't show this.")
	} else {
		rdb, err := openRedis(ctx, cfg.RedisAddr)
		if err != nil {
			return err
		}
		defer rdb.Close()
		store = score.NewRedisStore(rdb, sc.History())
		announce = bus.NewPublisher(ctx, rdb)
	}

	service := hype.NewServer(hype.NewScorer(sc, store))
	clips := hype.NewClipSender(ctx, clipperpb.NewClipperServiceProtobufClient(cfg.ClipperURL, &http.Client{}))
	service.OnSpike = clips.Send
	if announce != nil {
		service.OnReadings = announce.Readings
	}
	mux := http.NewServeMux()
	handler := hypepb.NewHypeServiceServer(service)
	mux.Handle(handler.PathPrefix(), http.MaxBytesHandler(handler, maxRequest))
	mux.Handle("/metrics", metrics.Handler())
	if profile {
		mux.HandleFunc("/debug/pprof/", pprof.Index)
		mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 2 * time.Minute}
	ln, err := net.Listen("tcp", cfg.HypeAddr)
	if err != nil {
		return fmt.Errorf("is another hype already running? %w", err)
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	fmt.Printf("Hype service on http://%s, waiting for chat from cmd/ingest.\n\n", ln.Addr())

	board := &scoreboard{threshold: sc.Threshold}
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case now := <-tick.C:
			spikes, behind := service.Drain()
			board.clear()
			if behind > 3*time.Second {
				fmt.Printf("Caught up on chat from the last %.0fs that ingest was holding.\n", behind.Seconds())
			}
			for _, s := range spikes {
				printSpike(s)
			}
			for _, note := range clips.Notes() {
				fmt.Println(note)
			}
			board.draw(service.Latest(), now)
		case err := <-errc:
			return err
		case <-ctx.Done():
			// Lets a batch being scored finish, so ingest gets its answer.
			stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			return srv.Shutdown(stopCtx)
		}
	}
}

const maxRequest = 32 << 20

func openRedis(ctx context.Context, addr string) (*redis.Client, error) {
	rdb := bus.Connect(addr)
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
	for _, login := range logins {
		dirs, err := filepath.Glob(filepath.Join(dir, login))
		if err != nil {
			return err
		}
		found := false
		for _, d := range dirs {
			files, err := filepath.Glob(filepath.Join(d, "*.jsonl")) // sorted, so oldest day first
			if err != nil {
				return err
			}
			if len(files) == 0 {
				continue
			}
			found = true
			if err := scoreFiles(ctx, log, files, sc); err != nil {
				return err
			}
		}
		if !found && login == "*" {
			return fmt.Errorf("no recordings in %s; run cmd/record first", dir)
		} else if !found {
			return fmt.Errorf("no recordings of %s in %s", login, dir)
		}
	}
	return nil
}

// scoreFiles replays one channel's recordings.
func scoreFiles(ctx context.Context, log *slog.Logger, files []string, sc score.Config) error {
	scorer := hype.NewScorer(sc, score.NewMemoryStore(sc.History()))
	var (
		set                      emotes.Set
		cur                      score.Second
		messages, spikes, scored int
	)
	flush := func() error {
		samples, found, err := scorer.Score(ctx, cur)
		for _, s := range samples {
			if s.Ready {
				scored++
			}
		}
		for _, s := range found {
			spikes++
			printSpike(s)
		}
		cur.Unix++
		cur.Messages = nil
		return err
	}
	for _, path := range files {
		_, err := record.ReadFile(path, func(m chat.Message) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			sec := m.ReceivedAt.Unix()
			if messages == 0 {
				set = loadEmotes(ctx, log, m.ChannelLogin, m.ChannelID)
				cur = score.Second{Unix: sec, Channels: []string{m.ChannelLogin}}
			}
			for cur.Unix < sec {
				if err := flush(); err != nil {
					return err
				}
				// Past a break nothing can fire, so skip the dead time instead of scoring through it.
				if sec-cur.Unix > int64(sc.Break) {
					cur.Unix = sec
				}
			}
			messages++
			set.Tag(&m)
			cur.Messages = append(cur.Messages, m)
			return nil
		})
		if err != nil {
			return err
		}
	}
	if messages == 0 {
		return nil
	}
	if err := flush(); err != nil {
		return err
	}
	fmt.Printf("%s: %d messages, %d spikes in %.2f h scored\n\n", cur.Channels[0], messages, spikes, float64(scored)/3600)
	return nil
}

func loadEmotes(ctx context.Context, log *slog.Logger, channel, id string) emotes.Set {
	set, err := emotes.Load(ctx, id)
	if err != nil {
		log.Warn("some emotes unavailable", "channel", channel, "err", err)
	}
	return set
}
