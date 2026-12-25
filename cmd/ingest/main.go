// Command ingest listens to live chat and delivers it to the hype service.
//
//	go run ./cmd/ingest -channels xqc,shroud
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
	"github.com/AbiPatti/hype-clip/internal/config"
	"github.com/AbiPatti/hype-clip/internal/emotes"
	"github.com/AbiPatti/hype-clip/internal/ingest"
	"github.com/AbiPatti/hype-clip/internal/live"
	"github.com/AbiPatti/hype-clip/rpc/hypepb"
)

func main() {
	channels := flag.String("channels", "", "comma-separated channel logins to watch")
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(log, live.ParseLogins(*channels)); err != nil {
		log.Error("ingest failed", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger, logins []string) error {
	if len(logins) == 0 {
		return errors.New("pass at least one channel, e.g. -channels xqc")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	src, err := live.Open(ctx, cfg, logins, log)
	if err != nil {
		return err
	}
	var names []string
	sets := map[string]emotes.Set{}
	for _, ch := range src.Channels() {
		set, err := emotes.Load(ctx, ch.ID)
		if err != nil {
			log.Warn("some emotes unavailable", "channel", ch.Login, "err", err)
		}
		sets[ch.Login] = set
		names = append(names, ch.Login)
	}

	buf := ingest.NewBuffer(names, time.Now())
	src.OnConnection = func(up bool) { buf.SetConnected(up, time.Now()) }
	sender := &ingest.Sender{
		Buffer: buf,
		Hype:   hypepb.NewHypeServiceProtobufClient(cfg.HypeURL, &http.Client{}),
		Log:    log,
	}
	log.Info("delivering chat", "channels", names, "to", cfg.HypeURL)

	// The sender stops after the source, so the last seconds still go out.
	sendCtx, stopSending := context.WithCancel(context.Background())
	defer stopSending()
	var wg sync.WaitGroup
	wg.Go(func() { sender.Run(sendCtx) })
	err = src.Run(ctx, func(m chat.Message) {
		sets[m.ChannelLogin].Tag(&m)
		buf.Add(m)
	})
	stopSending()
	wg.Wait()
	return err
}
