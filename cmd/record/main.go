// Command record saves live chat to disk for replay and threshold tuning.
//
//	go run ./cmd/record -channels xqc,shroud -for 3h
//	go run ./cmd/record -stats
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
	"github.com/AbiPatti/hype-clip/internal/config"
	"github.com/AbiPatti/hype-clip/internal/live"
	"github.com/AbiPatti/hype-clip/internal/record"
)

func main() {
	channels := flag.String("channels", "", "comma-separated channel logins to record")
	length := flag.Duration("for", 0, "stop after this long, e.g. 3h (default: until Ctrl+C)")
	maxGB := flag.Float64("max-gb", 5, "stop once all recordings together reach this size")
	stats := flag.Bool("stats", false, "show what has been recorded so far and exit")
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	cfg, err := config.Load()
	if err == nil {
		if *stats {
			err = printStats(cfg.DataDir)
		} else {
			err = run(log, cfg, live.ParseLogins(*channels), *length, int64(*maxGB*1e9))
		}
	}
	if err != nil {
		log.Error("record failed", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger, cfg config.Config, logins []string, length time.Duration, maxBytes int64) error {
	if len(logins) == 0 {
		return errors.New("pass at least one channel, e.g. -channels xqc")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if length > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, length)
		defer cancel()
	}

	src, err := live.Open(ctx, cfg, logins, log)
	if err != nil {
		return err
	}
	w, err := record.NewWriter(cfg.DataDir, maxBytes)
	if err != nil {
		return err
	}
	log.Info("recording", "channels", logins, "dir", cfg.DataDir, "used_mb", mb(w.Used()), "max_mb", mb(maxBytes))

	// Unlike watch, a full queue blocks instead of dropping: a recording must be complete.
	msgs := make(chan chat.Message, 8192)
	runErr := make(chan error, 1)
	go func() {
		runErr <- src.Run(ctx, func(m chat.Message) { msgs <- m })
		close(msgs)
	}()

	flush := time.NewTicker(2 * time.Second)
	defer flush.Stop()
	report := time.NewTicker(time.Minute)
	defer report.Stop()

	var saved int
	var writeErr error
	fail := func(err error) {
		if err != nil && writeErr == nil {
			writeErr = err
			stop()
		}
	}
	for open := true; open; {
		select {
		case m, ok := <-msgs:
			if !ok {
				open = false
				break
			}
			// After a failure keep emptying the queue so the reader can shut down.
			if writeErr != nil {
				break
			}
			if err := w.Write(m); err != nil {
				fail(err)
				break
			}
			saved++
		case <-flush.C:
			fail(w.Flush())
		case <-report.C:
			log.Info("recording", "saved", saved, "used_mb", mb(w.Used()))
		}
	}
	fail(w.Close())
	log.Info("stopped", "saved", saved, "used_mb", mb(w.Used()))
	return errors.Join(writeErr, <-runErr)
}

func printStats(dir string) error {
	stats, err := record.Stats(dir)
	if err != nil {
		return err
	}
	var total time.Duration
	for _, s := range stats {
		total += s.Covered
		fmt.Printf("%-20s %9d messages  %6.2f h", s.Channel, s.Messages, s.Covered.Hours())
		if s.Skipped > 0 {
			fmt.Printf("  (%d unreadable lines)", s.Skipped)
		}
		fmt.Println()
	}
	fmt.Printf("%d channels, %.2f h recorded in %s\n", len(stats), total.Hours(), dir)
	return nil
}

func mb(b int64) string { return fmt.Sprintf("%.1f", float64(b)/1e6) }
