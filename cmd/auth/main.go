// Command auth logs a Twitch account into HypeClip with the OAuth authorization code flow
// and saves the resulting token for the other commands to use.
package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"time"

	"github.com/AbiPatti/hype-clip/internal/config"
	"github.com/AbiPatti/hype-clip/internal/twitch"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "auth:", err)
		os.Exit(1)
	}
}

type result struct {
	login string
	err   error
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if err := cfg.RequireTwitch(); err != nil {
		return err
	}
	redirect, err := url.Parse(cfg.TwitchRedirectURI)
	if err != nil {
		return fmt.Errorf("bad TWITCH_REDIRECT_URI: %w", err)
	}
	oauth := &twitch.OAuth{
		ClientID:     cfg.TwitchClientID,
		ClientSecret: cfg.TwitchClientSecret,
		RedirectURI:  cfg.TwitchRedirectURI,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	state, err := randomState()
	if err != nil {
		return err
	}
	done := make(chan result, 1)
	// A refresh of the callback page must not block the handler once a result is in.
	finish := func(r result) {
		select {
		case done <- r:
		default:
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc(redirect.Path, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if e := q.Get("error"); e != "" {
			renderPage(w, false, q.Get("error_description"))
			finish(result{err: fmt.Errorf("authorization denied: %s", e)})
			return
		}
		// Constant-time compare so the state can't be guessed byte by byte from response timing.
		if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
			http.Error(w, "state mismatch", http.StatusBadRequest)
			return
		}

		login, err := completeLogin(r.Context(), oauth, q.Get("code"), cfg.TokenPath)
		if err != nil {
			renderPage(w, false, err.Error())
			finish(result{err: err})
			return
		}
		renderPage(w, true, login)
		finish(result{login: login})
	})

	ln, err := net.Listen("tcp", redirect.Host)
	if err != nil {
		return fmt.Errorf("listen on %s (is something else using the port?): %w", redirect.Host, err)
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	authURL := oauth.AuthCodeURL(state)
	fmt.Printf("Opening Twitch in your browser. If nothing opens, visit:\n\n  %s\n\n", authURL)
	openBrowser(authURL)

	select {
	case res := <-done:
		if res.err != nil {
			return res.err
		}
		fmt.Printf("Logged in as %s. Token saved to %s\n", res.login, cfg.TokenPath)
		return nil
	case <-ctx.Done():
		return errors.New("cancelled")
	}
}

func completeLogin(ctx context.Context, oauth *twitch.OAuth, code, tokenPath string) (string, error) {
	tok, err := oauth.Exchange(ctx, code)
	if err != nil {
		return "", fmt.Errorf("exchange code: %w", err)
	}
	// The token response doesn't say whose token it is; validate does.
	v, err := oauth.Validate(ctx, tok.AccessToken)
	if err != nil {
		return "", fmt.Errorf("validate token: %w", err)
	}
	tok.UserID, tok.Login = v.UserID, v.Login
	if err := twitch.SaveToken(tokenPath, tok); err != nil {
		return "", fmt.Errorf("save token: %w", err)
	}
	return v.Login, nil
}

func randomState() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func openBrowser(u string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	case "darwin":
		cmd = exec.Command("open", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	_ = cmd.Start() // best effort; the URL is printed too
}

var page = template.Must(template.New("page").Parse(`<!doctype html>
<html><head><meta charset="utf-8"><title>HypeClip</title>
<style>
  body{margin:0;height:100vh;display:grid;place-items:center;background:#0b0b10;color:#e8e8f0;
       font:16px/1.5 ui-sans-serif,system-ui,-apple-system,"Segoe UI",sans-serif}
  .card{padding:40px 48px;border:1px solid #23232f;border-radius:16px;background:#12121a;text-align:center}
  h1{margin:0 0 8px;font-size:22px} p{margin:0;color:#9a9ab0}
  .ok{color:#7cf29c} .bad{color:#ff6b81}
</style></head>
<body><div class="card">
{{if .OK}}<h1 class="ok">Connected</h1><p>Logged in as <b>{{.Detail}}</b>. You can close this tab.</p>
{{else}}<h1 class="bad">Login failed</h1><p>{{.Detail}}</p>{{end}}
</div></body></html>`))

func renderPage(w http.ResponseWriter, ok bool, detail string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = page.Execute(w, struct {
		OK     bool
		Detail string
	}{ok, detail})
}
