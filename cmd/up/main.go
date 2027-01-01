// Command up builds and runs the whole live system: Redis (through Docker), hype, clipper, ingest and
// the dashboard. Ctrl+C stops everything except Redis.
//
//	go run ./cmd/up          # practice mode: no clips are made
//	go run ./cmd/up -clips   # makes real, public clips under the logged-in account
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/AbiPatti/hype-clip/internal/config"
)

const stopWait = 10 * time.Second

func main() {
	clips := flag.Bool("clips", false, "make real, public clips (default: practice mode, nothing is sent to Twitch)")
	channels := flag.String("channels", "", "comma-separated channel logins to start with (default: choose them on the page)")
	flag.Parse()
	if err := run(*clips, *channels); err != nil {
		fmt.Fprintln(os.Stderr, "up:", err)
		os.Exit(1)
	}
}

func run(clips bool, channels string) error {
	if flag.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q; separate channels with commas and no spaces", flag.Arg(0))
	}
	if _, err := os.Stat("web"); err != nil {
		return errors.New("run this from the project folder")
	}
	if _, err := os.Stat("web/dist/index.html"); err != nil {
		return errors.New("the page isn't built yet. Run: npm --prefix web install, then: npm --prefix web run build")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	// Checked together, so a system that is already running is reported before anything starts.
	for name, addr := range map[string]string{"hype": cfg.HypeAddr, "clipper": cfg.ClipperAddr, "ingest": cfg.IngestAddr, "api": cfg.APIAddr} {
		if reachable(addr) {
			return fmt.Errorf("%s is already running on %s; stop it first", name, addr)
		}
	}
	if err := startRedis(ctx, cfg.RedisAddr); err != nil {
		return err
	}
	fmt.Println("Building...")
	if err := tool(ctx, "go", "build", "-o", "bin"+string(filepath.Separator), "./cmd/hype", "./cmd/clipper", "./cmd/ingest", "./cmd/api"); err != nil {
		return fmt.Errorf("build: %w", err)
	}

	clipper := []string{"-dry-run"}
	if clips {
		clipper = nil
	}
	services := []struct {
		name string
		args []string
	}{{"hype", nil}, {"clipper", clipper}, {"ingest", []string{"-channels", channels}}, {"api", nil}}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	var out sync.Mutex
	for _, s := range services {
		path := filepath.Join("bin", s.name)
		if runtime.GOOS == "windows" {
			path += ".exe"
		}
		cmd := exec.CommandContext(ctx, path, s.args...)
		// On Windows, Ctrl+C reaches every program in the terminal by itself, and there is no way to
		// send it to just one.
		cmd.Cancel = func() error {
			if runtime.GOOS == "windows" {
				if errors.Is(context.Cause(ctx), context.Canceled) {
					return nil
				}
				return cmd.Process.Kill()
			}
			return cmd.Process.Signal(os.Interrupt)
		}
		cmd.WaitDelay = stopWait
		// Only stderr: hype's stdout is a scoreboard that redraws itself, which the page replaces.
		logs, err := cmd.StderrPipe()
		if err != nil {
			return err
		}
		if err := cmd.Start(); err != nil {
			cancel(err)
			wg.Wait()
			return err
		}
		wg.Go(func() {
			relay(&out, s.name, logs)
			err := cmd.Wait()
			if ctx.Err() == nil {
				cancel(fmt.Errorf("%s stopped, so everything else was stopped too (%v)", s.name, err))
			}
		})
	}
	wg.Wait()
	if err := context.Cause(ctx); !errors.Is(err, context.Canceled) {
		return err
	}
	fmt.Println("Stopped. Redis is still running; to stop it: docker compose -f deploy/compose.yaml down")
	return nil
}

func relay(out *sync.Mutex, name string, r io.Reader) {
	for sc := bufio.NewScanner(r); sc.Scan(); {
		out.Lock()
		fmt.Printf("%-8s %s\n", name, sc.Text())
		out.Unlock()
	}
}

func reachable(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func startRedis(ctx context.Context, addr string) error {
	if reachable(addr) {
		return nil
	}
	fmt.Println("Starting Redis...")
	if err := tool(ctx, "docker", "compose", "-f", "deploy/compose.yaml", "up", "-d", "--wait"); err != nil {
		return fmt.Errorf("no Redis is running, and Docker couldn't start it (is Docker Desktop open?): %w", err)
	}
	if !reachable(addr) {
		return fmt.Errorf("the Redis that Docker started is not on %s; check REDIS_ADDR", addr)
	}
	return nil
}

func tool(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}
