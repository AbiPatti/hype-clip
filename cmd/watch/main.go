// Command watch streams live chat from one or more Twitch channels to the terminal,
// with a per-channel message rate every few seconds.
//
//	go run ./cmd/watch -channels xqc,shroud
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
	"github.com/AbiPatti/hype-clip/internal/config"
	"github.com/AbiPatti/hype-clip/internal/twitch"
	"github.com/AbiPatti/hype-clip/internal/twitch/eventsub"
)

func main() {
	channels := flag.String("channels", "", "comma-separated channel logins to watch")
	quiet := flag.Bool("quiet", false, "print only the rate summary, not every message")
	every := flag.Duration("every", 5*time.Second, "how often to print the rate summary")
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if err := run(log, splitLogins(*channels), *quiet, *every); err != nil && !errors.Is(err, context.Canceled) {
		log.Error("watch failed", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger, logins []string, quiet bool, every time.Duration) error {
	if len(logins) == 0 {
		return errors.New("pass at least one channel, e.g. -channels xqc")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	oauth := &twitch.OAuth{ClientID: cfg.TwitchClientID, ClientSecret: cfg.TwitchClientSecret, RedirectURI: cfg.TwitchRedirectURI}
	tokens, err := twitch.NewTokenSource(oauth, cfg.TokenPath)
	if err != nil {
		return err
	}
	helix := &twitch.Helix{ClientID: cfg.TwitchClientID, Tokens: tokens}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	users, err := helix.UsersByLogin(ctx, logins)
	if err != nil {
		return fmt.Errorf("look up channels: %w", err)
	}
	if missing := missingLogins(logins, users); len(missing) > 0 {
		return fmt.Errorf("unknown channel(s): %s", strings.Join(missing, ", "))
	}
	userID, login := tokens.User()
	log.Info("watching", "channels", logins, "as", login)

	go func() {
		if err := tokens.KeepValid(ctx, log); err != nil {
			log.Error("token no longer valid; run cmd/auth again", "err", err)
			stop()
		}
	}()

	// The read loop hands messages to this channel so printing never stalls the socket.
	msgs := make(chan chat.Message, 1024)
	client := &eventsub.Client{
		Logger: log,
		Subscribe: func(ctx context.Context, sessionID string) error {
			for _, u := range users {
				if _, err := helix.SubscribeChatMessages(ctx, sessionID, u.ID, userID); err != nil {
					var apiErr *twitch.APIError
					if errors.As(err, &apiErr) && apiErr.Status >= 400 && apiErr.Status < 500 && apiErr.Status != 429 {
						return eventsub.Permanent(fmt.Errorf("%s: %w", u.Login, err))
					}
					return fmt.Errorf("%s: %w", u.Login, err)
				}
			}
			return nil
		},
		OnChat: func(m chat.Message) {
			select {
			case msgs <- m:
			default: // terminal can't keep up; dropping display lines is fine
			}
		},
	}

	errc := make(chan error, 1)
	go func() { errc <- client.Run(ctx) }()

	counts := map[string]int{}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case m := <-msgs:
			counts[m.ChannelLogin]++
			if !quiet {
				printMessage(m)
			}
		case <-tick.C:
			printRates(counts, every)
			clear(counts)
		case err := <-errc:
			return err
		}
	}
}

func printMessage(m chat.Message) {
	lag := m.ReceivedAt.Sub(m.SentAt).Milliseconds()
	fmt.Printf("\x1b[2m%-14s %4dms\x1b[0m %s%s\x1b[0m: %s\n",
		m.ChannelLogin, lag, ansiColor(m.Color), m.UserName, highlightEmotes(m))
}

func printRates(counts map[string]int, every time.Duration) {
	names := make([]string, 0, len(counts))
	for n := range counts {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString("\x1b[1;35m── rate ")
	for _, n := range names {
		fmt.Fprintf(&b, " %s %.1f/s", n, float64(counts[n])/every.Seconds())
	}
	if len(names) == 0 {
		b.WriteString(" (quiet)")
	}
	b.WriteString("\x1b[0m")
	fmt.Println(b.String())
}

// highlightEmotes renders native emote names in bold so bursts are easy to spot.
func highlightEmotes(m chat.Message) string {
	if len(m.Emotes) == 0 {
		return m.Text
	}
	names := make(map[string]bool, len(m.Emotes))
	for _, e := range m.Emotes {
		names[e.Name] = true
	}
	words := strings.Fields(m.Text)
	for i, w := range words {
		if names[w] {
			words[i] = "\x1b[1;33m" + w + "\x1b[0m"
		}
	}
	return strings.Join(words, " ")
}

// ansiColor turns a chatter's #RRGGBB name color into a 24-bit terminal color.
func ansiColor(hex string) string {
	if len(hex) != 7 || hex[0] != '#' {
		return "\x1b[1m"
	}
	v, err := strconv.ParseUint(hex[1:], 16, 32)
	if err != nil {
		return "\x1b[1m"
	}
	return fmt.Sprintf("\x1b[1;38;2;%d;%d;%dm", v>>16, (v>>8)&0xff, v&0xff)
}

func splitLogins(s string) []string {
	var out []string
	for _, l := range strings.Split(s, ",") {
		if l = strings.ToLower(strings.TrimSpace(l)); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func missingLogins(want []string, got []twitch.User) []string {
	found := make(map[string]bool, len(got))
	for _, u := range got {
		found[u.Login] = true
	}
	var missing []string
	for _, l := range want {
		if !found[l] {
			missing = append(missing, l)
		}
	}
	return missing
}
