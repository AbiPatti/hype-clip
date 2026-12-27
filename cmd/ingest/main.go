// Command ingest listens to live chat and delivers it to the hype service.
//
//	go run ./cmd/ingest                        # waits for channels to be chosen on the dashboard
//	go run ./cmd/ingest -channels xqc,shroud   # starts with these
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"time"

	"github.com/AbiPatti/hype-clip/internal/config"
	"github.com/AbiPatti/hype-clip/internal/emotes"
	"github.com/AbiPatti/hype-clip/internal/ingest"
	"github.com/AbiPatti/hype-clip/internal/live"
	"github.com/AbiPatti/hype-clip/internal/metrics"
	"github.com/AbiPatti/hype-clip/rpc/hypepb"
	"github.com/AbiPatti/hype-clip/rpc/ingestpb"
)

const maxRequest = 1 << 20

func main() {
	channels := flag.String("channels", "", "comma-separated channel logins to start with (default: wait for the dashboard)")
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(log, live.ParseLogins(*channels)); err != nil {
		log.Error("ingest failed", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger, logins []string) error {
	if flag.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q; separate channels with commas and no spaces", flag.Arg(0))
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	// Fails now if there is no login, instead of when channels are chosen.
	if _, _, err := live.Login(cfg); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ln, err := net.Listen("tcp", cfg.IngestAddr)
	if err != nil {
		return fmt.Errorf("is another ingest already running? %w", err)
	}
	defer ln.Close()

	buf := ingest.NewBuffer(nil, time.Now())
	watcher := &ingest.Watcher{
		Buffer: buf,
		Log:    log,
		Emotes: emotes.Load,
		Open: func(ctx context.Context, logins []string, onConnection func(bool)) (ingest.Source, error) {
			src, err := live.Open(ctx, cfg, logins, log)
			if err != nil {
				return nil, err
			}
			src.OnConnection = onConnection
			return src, nil
		},
	}
	watcher.Start(ctx)
	sender := &ingest.Sender{
		Buffer: buf,
		Hype:   hypepb.NewHypeServiceProtobufClient(cfg.HypeURL, &http.Client{}),
		Log:    log,
	}
	// The sender stops after the watcher, so the last seconds still go out.
	sendCtx, stopSending := context.WithCancel(context.Background())
	defer stopSending()
	var wg sync.WaitGroup
	wg.Go(func() { sender.Run(sendCtx) })

	if len(logins) > 0 {
		if _, err := watcher.SetChannels(ctx, &ingestpb.SetChannelsRequest{Channels: logins}); err != nil {
			return err
		}
	} else {
		log.Info("waiting for channels to be chosen on the dashboard")
	}

	handler := ingestpb.NewIngestServiceServer(watcher)
	mux := http.NewServeMux()
	mux.Handle(handler.PathPrefix(), http.MaxBytesHandler(handler, maxRequest))
	mux.Handle("/metrics", metrics.Handler())
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 2 * time.Minute}
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(ln) }()
	log.Info("ready", "listening", ln.Addr(), "delivering_to", cfg.HypeURL)

	select {
	case err = <-failed:
	case <-ctx.Done():
		srv.Close()
	}
	watcher.Stop()
	stopSending()
	wg.Wait()
	return err
}
