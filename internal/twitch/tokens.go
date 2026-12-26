package twitch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

var ErrNotLoggedIn = errors.New("no saved Twitch login: run `go run ./cmd/auth` first")

// refreshMargin refreshes tokens a little early so a request never goes out with a token
// that expires in flight.
const refreshMargin = 5 * time.Minute

// TokenSource hands out a valid user access token, refreshing and persisting it as needed.
// Safe for concurrent use.
type TokenSource struct {
	oauth *OAuth
	path  string

	mu  sync.Mutex
	tok Token
}

func NewTokenSource(o *OAuth, path string) (*TokenSource, error) {
	tok, err := LoadToken(path)
	if err != nil {
		return nil, err
	}
	return &TokenSource{oauth: o, path: path, tok: *tok}, nil
}

func (s *TokenSource) Token(ctx context.Context) (Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tok.expiresWithin(refreshMargin) {
		if err := s.refreshLocked(ctx); err != nil {
			return Token{}, err
		}
	}
	return s.tok, nil
}

// Refresh forces a new access token. Used when Twitch rejects a token before its expiry
// (revoked, password changed, app disconnected).
func (s *TokenSource) Refresh(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refreshLocked(ctx)
}

func (s *TokenSource) refreshLocked(ctx context.Context) error {
	// Several of our programs share this file, so another one may have refreshed already.
	if saved, err := LoadToken(s.path); err == nil && saved.AccessToken != s.tok.AccessToken {
		s.tok = *saved
		if !s.tok.expiresWithin(refreshMargin) {
			return nil
		}
	}
	next, err := s.oauth.Refresh(ctx, s.tok.RefreshToken)
	if err != nil {
		return fmt.Errorf("refresh token: %w", err)
	}
	next.UserID, next.Login = s.tok.UserID, s.tok.Login
	s.tok = *next
	return SaveToken(s.path, next)
}

// User is the Twitch account the token belongs to.
func (s *TokenSource) User() (id, login string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tok.UserID, s.tok.Login
}

// HasScope reports whether the user granted a permission when logging in.
func (s *TokenSource) HasScope(scope string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.tok.Scopes, scope)
}

// KeepValid validates the token now and then every hour until ctx ends. It returns an error
// only when the token is invalid and can't be refreshed; network hiccups are logged and retried
// on the next tick.
func (s *TokenSource) KeepValid(ctx context.Context, log *slog.Logger) error {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		err := s.validate(ctx)
		var apiErr *APIError
		// Twitch answers 400 or 401 when the refresh token itself is dead. Anything else is transient.
		if errors.As(err, &apiErr) && (apiErr.Status == 400 || apiErr.Status == 401) {
			return err
		}
		if err != nil && ctx.Err() == nil {
			log.Warn("token validation failed, will retry", "err", err)
		}

		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

func (s *TokenSource) validate(ctx context.Context) error {
	tok, err := s.Token(ctx)
	if err != nil {
		return err
	}
	_, err = s.oauth.Validate(ctx, tok.AccessToken)
	if errors.Is(err, ErrInvalidToken) {
		return s.Refresh(ctx)
	}
	return err
}

func LoadToken(path string) (*Token, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotLoggedIn
	}
	if err != nil {
		return nil, err
	}
	var t Token
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return &t, nil
}

func SaveToken(path string, t *Token) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	// Write then rename: a crash mid-write must never leave a truncated token behind,
	// since the refresh token inside can't be recovered without logging in again.
	// The process ID keeps two programs from writing the same temporary file.
	tmp := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
