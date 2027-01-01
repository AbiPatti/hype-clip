// Command clipper turns spikes from the hype service into Twitch clips.
//
//	go run ./cmd/clipper            # makes real, public clips under the logged-in account
//	go run ./cmd/clipper -dry-run   # does everything except ask Twitch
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
	"sync"
	"time"

	"github.com/AbiPatti/hype-clip/internal/archive"
	"github.com/AbiPatti/hype-clip/internal/bus"
	"github.com/AbiPatti/hype-clip/internal/clipper"
	"github.com/AbiPatti/hype-clip/internal/config"
	"github.com/AbiPatti/hype-clip/internal/live"
	"github.com/AbiPatti/hype-clip/rpc/clipperpb"
)

const maxRequest = 1 << 20

func main() {
	dryRun := flag.Bool("dry-run", false, "pretend to make clips: no Twitch login needed, nothing saved")
	perHour := flag.Int("max-per-hour", 30, "most clips to make in any hour, across all channels")
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(log, *dryRun, *perHour); err != nil {
		log.Error("clipper failed", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger, dryRun bool, perHour int) error {
	if flag.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flag.Arg(0))
	}
	if perHour < 1 {
		return errors.New("-max-per-hour must be at least 1")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithCancelCause(sigCtx)
	defer cancel(nil)

	// First, so a second clipper stops here instead of continuing the first one's clips.
	ln, err := net.Listen("tcp", cfg.ClipperAddr)
	if err != nil {
		return fmt.Errorf("is another clipper already running? %w", err)
	}
	defer ln.Close()

	service := &clipper.Service{Log: log, MaxPerHour: perHour}
	path := ""
	if dryRun {
		service.Twitch = &clipper.DryRun{}
	} else {
		helix, tokens, err := live.Login(cfg)
		if err != nil {
			return err
		}
		if !tokens.HasScope("clips:edit") {
			return errors.New("the saved Twitch login can't create clips: run `go run ./cmd/auth` again")
		}
		service.Twitch = helix
		service.UserID, _ = tokens.User()
		path = filepath.Join(cfg.DataDir, "clips.jsonl")
		go func() {
			if err := tokens.KeepValid(ctx, log); err != nil {
				cancel(fmt.Errorf("the Twitch login expired, run cmd/auth again: %w", err))
			}
		}()
	}
	if service.Journal, err = clipper.OpenJournal(path); err != nil {
		return err
	}
	defer service.Journal.Close()
	// Only the dashboard needs this, so clips are made whether or not Redis is running.
	rdb := bus.Connect(cfg.RedisAddr)
	defer rdb.Close()
	service.OnChange = bus.NewPublisher(ctx, rdb).Clip
	if cfg.KinesisStream != "" && !dryRun {
		send, err := archive.Kinesis(ctx, cfg.KinesisStream)
		if err != nil {
			return err
		}
		outbox, err := archive.Open(filepath.Join(cfg.DataDir, "clips-sent.txt"), send, log)
		if err != nil {
			return err
		}
		service.OnReady = outbox.Add
		var sending sync.WaitGroup
		sending.Go(func() { outbox.Run(ctx) })
		defer sending.Wait()
		log.Info("saving clip history to AWS", "stream", cfg.KinesisStream)
	}
	service.Start(ctx)

	handler := clipperpb.NewClipperServiceServer(service)
	mux := http.NewServeMux()
	mux.Handle(handler.PathPrefix(), http.MaxBytesHandler(handler, maxRequest))
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 2 * time.Minute}
	go func() {
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			cancel(err)
		}
	}()
	if dryRun {
		log.Info("DRY RUN: no clips will be made", "listening", ln.Addr())
	} else {
		log.Info("making real, public clips", "listening", ln.Addr(), "saving_to", path)
	}

	<-ctx.Done()
	stopCtx, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	err = srv.Shutdown(stopCtx)
	service.Wait()
	if sigCtx.Err() != nil {
		return err
	}
	return context.Cause(ctx)
}
