// Command api serves the dashboard.
//
//	go run ./cmd/api                                  # live: shows what the other services are doing
//	go run ./cmd/api -replay 2026-12-24 -from 17:35   # plays recorded chat, needs nothing else running
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"github.com/AbiPatti/hype-clip/internal/bus"
	"github.com/AbiPatti/hype-clip/internal/clipper"
	"github.com/AbiPatti/hype-clip/internal/config"
	"github.com/AbiPatti/hype-clip/internal/dashboard"
	"github.com/AbiPatti/hype-clip/internal/hype"
	"github.com/AbiPatti/hype-clip/internal/playback"
	"github.com/AbiPatti/hype-clip/internal/score"
	"github.com/AbiPatti/hype-clip/rpc/clipperpb"
	"github.com/AbiPatti/hype-clip/rpc/dashboardpb"
	"github.com/AbiPatti/hype-clip/rpc/hypepb"
	"github.com/AbiPatti/hype-clip/rpc/ingestpb"
)

const (
	maxRequest  = 1 << 20
	callTimeout = 3 * time.Second
)

func main() {
	replay := flag.String("replay", "", "play the chat recorded on this day (2026-12-24) instead of showing live chat")
	from := flag.String("from", "", "with -replay: local time to start at, such as 17:35")
	web := flag.String("web", "web/dist", "folder with the built page")
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(log, *replay, *from, *web); err != nil && !errors.Is(err, context.Canceled) {
		log.Error("api failed", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger, replay, from, web string) error {
	if flag.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flag.Arg(0))
	}
	if from != "" && replay == "" {
		return errors.New("-from only works with -replay")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithCancelCause(sigCtx)
	defer cancel(nil)

	ln, err := net.Listen("tcp", cfg.APIAddr)
	if err != nil {
		return fmt.Errorf("is another api already running? %w", err)
	}
	defer ln.Close()

	var server *dashboard.Server
	if replay != "" {
		if server, err = startReplay(ctx, cancel, log, cfg, replay, from); err != nil {
			return err
		}
	} else {
		server = startLive(ctx, cfg)
	}

	srv := &http.Server{Handler: routes(server, web), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 2 * time.Minute}
	go func() {
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			cancel(err)
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	log.Info("dashboard ready", "open", "http://localhost:"+port)

	<-ctx.Done()
	server.Close()
	stopCtx, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	err = srv.Shutdown(stopCtx)
	if sigCtx.Err() != nil {
		return err
	}
	return context.Cause(ctx)
}

func routes(server *dashboard.Server, web string) http.Handler {
	mux := http.NewServeMux()
	rpc := dashboardpb.NewDashboardServiceServer(server)
	mux.Handle(rpc.PathPrefix(), http.MaxBytesHandler(rpc, maxRequest))
	mux.Handle("/events", server.Events())
	mux.Handle("/", page(web))
	return mux
}

// startLive follows the other services. None of them has to be running yet.
func startLive(ctx context.Context, cfg config.Config) *dashboard.Server {
	client := &http.Client{Timeout: callTimeout}
	scores := hypepb.NewHypeServiceProtobufClient(cfg.HypeURL, client)
	clips := clipperpb.NewClipperServiceProtobufClient(cfg.ClipperURL, client)
	// Starting on new channels looks them up and loads their emotes, which takes a few seconds.
	ingest := ingestpb.NewIngestServiceProtobufClient(cfg.IngestURL, &http.Client{Timeout: 30 * time.Second})
	rdb := bus.Connect(cfg.RedisAddr)

	server := dashboard.NewServer(clips, ingest, "")
	go bus.Listener{Readings: server.Readings, Clip: server.Clip, Joined: server.Resync}.Listen(ctx, rdb)
	go server.Watch(ctx, dashboard.Checks{
		Redis: func(ctx context.Context) error { return rdb.Ping(ctx).Err() },
		Hype: func(ctx context.Context) error {
			_, err := scores.GetScores(ctx, &hypepb.GetScoresRequest{})
			return err
		},
		Clipper: func(ctx context.Context) (bool, error) {
			r, err := clips.ListClips(ctx, &clipperpb.ListClipsRequest{Limit: 1})
			return r.GetDryRun(), err
		},
		Ingest: func(ctx context.Context) (*ingestpb.Watching, error) {
			return ingest.GetWatching(ctx, &ingestpb.GetWatchingRequest{})
		},
	})
	return server
}

// startReplay runs hype and the clipper inside this process, on recorded chat. The clipper only
// pretends: Twitch can't clip a stream that is over.
func startReplay(ctx context.Context, cancel context.CancelCauseFunc, log *slog.Logger, cfg config.Config, day, from string) (*dashboard.Server, error) {
	log.Info("loading recorded chat", "day", day)
	rec, err := playback.Load(ctx, cfg.DataDir, day, from)
	if err != nil {
		return nil, err
	}
	for _, w := range rec.Warnings {
		log.Warn(w)
	}
	journal, err := clipper.ReadFinished(filepath.Join(cfg.DataDir, "clips.jsonl"))
	if err != nil {
		return nil, err
	}
	clips := &clipper.Service{Twitch: &clipper.DryRun{}, Journal: journal, Log: log, MaxPerHour: 1000}
	server := dashboard.NewServer(clips, nil, day)
	clips.OnChange = server.Clip
	clips.Start(ctx)
	sender := hype.NewClipSender(ctx, clips)
	go server.Watch(ctx, dashboard.Checks{
		Clipper: func(context.Context) (bool, error) { return true, nil },
		Ingest: func(context.Context) (*ingestpb.Watching, error) {
			return &ingestpb.Watching{Channels: rec.Channels}, nil
		},
	})
	log.Info("replaying", "channels", rec.Channels, "messages", rec.Messages,
		"from", rec.Start.Format("15:04"), "to", rec.End.Format("15:04"))

	go func() {
		for {
			sc := score.DefaultConfig()
			scorer := hype.NewServer(hype.NewScorer(sc, score.NewMemoryStore(sc.History())))
			scorer.OnReadings = server.Readings
			// Spikes in the lead-in are already past, so only later ones are clipped.
			err := rec.Play(ctx, scorer, func() {
				scorer.OnSpike = sender.Send
				server.Resync()
			})
			if err != nil {
				cancel(err)
				return
			}
			log.Info("the recording ended, starting over")
			server.Reset()
		}
	}()
	return server, nil
}

func page(dir string) http.Handler {
	files := http.FileServer(http.Dir(dir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := os.Stat(filepath.Join(dir, "index.html")); err != nil {
			http.Error(w, "The page isn't built yet. Run:\n\n  npm --prefix web install\n  npm --prefix web run build\n\nthen reload.", http.StatusNotFound)
			return
		}
		if r.URL.Path == "/" {
			w.Header().Set("Cache-Control", "no-cache") // or a rebuilt page would keep loading old scripts
		}
		files.ServeHTTP(w, r)
	})
}
