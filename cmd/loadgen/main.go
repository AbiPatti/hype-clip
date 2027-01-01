// Command loadgen load-tests ingest's delivery code, hype and Redis with synthetic chat. It starts its
// own hype service, without a clipper, so it can't touch the live system or make clips.
//
//	docker compose -f deploy/loadtest/compose.yaml up -d
//	go run ./cmd/loadgen -rate 50000 -channels 100 -for 5m
package main

import (
	"context"
	"encoding/csv"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"time"

	"github.com/AbiPatti/hype-clip/internal/bus"
	"github.com/AbiPatti/hype-clip/internal/config"
	"github.com/AbiPatti/hype-clip/internal/loadtest"
	"github.com/AbiPatti/hype-clip/internal/metrics"
)

const (
	hypeAddr = "127.0.0.1:8190"
	ownAddr  = "127.0.0.1:8192" // for Prometheus
	noAddr   = "http://127.0.0.1:1"
	target   = 50 * time.Millisecond
)

type options struct {
	rate, channels, ingests int
	length, warmup          time.Duration
	redis, csv, profile     string
}

func main() {
	var o options
	flag.IntVar(&o.rate, "rate", 50_000, "messages per minute, over all channels")
	flag.IntVar(&o.channels, "channels", 100, "how many channels share the messages")
	flag.IntVar(&o.ingests, "ingests", 10, "simulated ingest processes, which share the channels")
	flag.DurationVar(&o.length, "for", time.Minute, "how long to measure")
	flag.DurationVar(&o.warmup, "warmup", 10*time.Second, "load before measuring starts")
	flag.StringVar(&o.redis, "redis", "127.0.0.1:6380", "Redis for the test; don't use the live one")
	flag.StringVar(&o.csv, "csv", "", "save every measured delivery to this file")
	flag.StringVar(&o.profile, "profile", "", "save a CPU profile of hype to this file, for go tool pprof")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	passed, err := run(ctx, o)
	if err != nil {
		if ctx.Err() != nil {
			err = errors.New("stopped early, no result")
		}
		fmt.Fprintln(os.Stderr, "loadgen:", err)
		os.Exit(1)
	}
	if !passed {
		os.Exit(2)
	}
}

func run(ctx context.Context, o options) (passed bool, err error) {
	switch {
	case flag.NArg() > 0:
		return false, fmt.Errorf("unexpected argument %q", flag.Arg(0))
	case o.rate <= 0 || o.channels <= 0 || o.ingests <= 0:
		return false, errors.New("-rate, -channels and -ingests must be above zero")
	case o.length < time.Second || o.warmup < 0 || o.length%time.Second != 0 || o.warmup%time.Second != 0:
		return false, errors.New("-for and -warmup must be whole seconds, and -for at least 1s")
	case o.profile != "" && o.length < 10*time.Second:
		return false, errors.New("-profile needs -for 10s or more")
	}
	cfg, err := config.Load()
	if err != nil {
		return false, err
	}
	if o.redis == cfg.RedisAddr {
		return false, fmt.Errorf("%s is the live system's Redis; the test needs its own", o.redis)
	}
	rdb := bus.Connect(o.redis)
	defer rdb.Close()
	if err := rdb.Ping(ctx).Err(); err != nil {
		return false, fmt.Errorf("no Redis at %s (start it with: docker compose -f deploy/loadtest/compose.yaml up -d): %w", o.redis, err)
	}
	samples, err := loadtest.Samples(cfg.DataDir)
	if err != nil {
		return false, err
	}
	source := "recorded chat"
	if len(samples) == 0 {
		samples, source = loadtest.MadeUp(), "a few made-up lines"
	}

	ln, err := net.Listen("tcp", ownAddr)
	if err != nil {
		return false, fmt.Errorf("is another loadgen already running? %w", err)
	}
	mux := http.NewServeMux()
	mux.Handle("/metrics", metrics.Handler())
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	hype, err := startHype(ctx, o.redis)
	if err != nil {
		return false, err
	}
	defer func() { _ = hype.Process.Kill() }()

	fmt.Printf("%s: %d messages/min, %d channels, %d ingests, %s after %s warmup. Text from %s.\n", time.Now().Format(time.DateTime),
		o.rate, o.channels, min(o.ingests, o.channels), o.length, o.warmup, source)
	profiled := make(chan error, 1)
	if o.profile != "" {
		go func() { profiled <- saveProfile(ctx, o) }()
	} else {
		profiled <- nil
	}
	res, err := loadtest.Run(ctx, loadtest.Config{
		HypeURL: "http://" + hypeAddr, Rate: o.rate, Channels: o.channels, Ingests: o.ingests,
		Warmup: o.warmup, For: o.length, Samples: samples,
		Log: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})),
	}, rdb)
	if err != nil {
		return false, err
	}
	if err := <-profiled; err != nil {
		return false, fmt.Errorf("profile: %w", err)
	}
	_ = hype.Process.Kill()
	_ = hype.Wait()
	if o.csv != "" {
		if err := saveCSV(o.csv, res.Seconds); err != nil {
			return false, err
		}
	}
	return report(o, res), nil
}

func startHype(ctx context.Context, redis string) (*exec.Cmd, error) {
	path := filepath.Join("bin", "hype")
	if runtime.GOOS == "windows" {
		path += ".exe"
	}
	if c, err := net.DialTimeout("tcp", hypeAddr, 300*time.Millisecond); err == nil {
		c.Close()
		return nil, fmt.Errorf("something is already running on %s; stop it first", hypeAddr)
	}
	build := exec.CommandContext(ctx, "go", "build", "-o", path, "./cmd/hype")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		return nil, fmt.Errorf("build hype (run this from the project folder): %w", err)
	}
	cmd := exec.CommandContext(ctx, path, "-pprof")
	cmd.Env = append(os.Environ(), "HYPE_ADDR="+hypeAddr, "REDIS_ADDR="+redis, "CLIPPER_URL="+noAddr)
	cmd.Stdout, cmd.Stderr = io.Discard, os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	for range 50 {
		if c, err := net.DialTimeout("tcp", hypeAddr, 100*time.Millisecond); err == nil {
			c.Close()
			return cmd, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = cmd.Process.Kill()
	return nil, errors.New("hype didn't start")
}

// saveProfile covers the measured time only.
func saveProfile(ctx context.Context, o options) error {
	// Matches the 5 seconds loadtest.Run spends on history.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(5*time.Second + o.warmup):
	}
	url := fmt.Sprintf("http://%s/debug/pprof/profile?seconds=%d", hypeAddr, int(o.length.Seconds())-2)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New(resp.Status)
	}
	f, err := os.Create(o.profile)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, resp.Body)
	return errors.Join(err, f.Close())
}

func saveCSV(path string, seconds []loadtest.Second) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	_ = w.Write([]string{"unix", "ingest", "latency_ms", "call_ms"})
	for _, s := range seconds {
		_ = w.Write([]string{strconv.FormatInt(s.Unix, 10), strconv.Itoa(s.Ingest), ms(s.Latency), ms(s.Call)})
	}
	w.Flush()
	return errors.Join(w.Error(), f.Close())
}

func ms(d time.Duration) string { return strconv.FormatFloat(d.Seconds()*1000, 'f', 2, 64) }

func report(o options, r loadtest.Result) bool {
	var latency, call []time.Duration
	for _, s := range r.Seconds {
		latency, call = append(latency, s.Latency), append(call, s.Call)
	}
	line := func(name string, v []time.Duration) {
		fmt.Printf("  %-22s p50 %8s   p95 %8s   p99 %8s   max %8s ms\n", name, ms(loadtest.Percentile(v, 50)),
			ms(loadtest.Percentile(v, 95)), ms(loadtest.Percentile(v, 99)), ms(loadtest.Percentile(v, 100)))
	}
	fmt.Printf("  sent %d, stored in Redis %d, lost %d\n", r.Sent, r.Stored, r.Lost())
	fmt.Printf("  sustained %.0f messages/min over %s, %d deliveries of %d, %d failed calls\n", r.Rate, r.Measured, len(r.Seconds), r.Expected, r.FailedCalls)
	line("due until confirmed", latency)
	line("call only", call)
	fmt.Printf("  Redis memory at the end: %.0f MB\n", float64(r.RedisBytes)/(1<<20))

	p99 := loadtest.Percentile(latency, 99)
	passed := r.Lost() == 0 && r.Undelivered == 0 && len(r.Seconds) == r.Expected && r.Rate >= 0.99*float64(o.rate) && p99 < target
	if passed {
		fmt.Println("  PASS")
	} else {
		fmt.Printf("  FAIL (needs nothing lost, the full rate, and p99 under %s)\n", target)
	}
	return passed
}
