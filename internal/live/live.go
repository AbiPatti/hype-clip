// Package live turns a saved Twitch login and a list of channels into a stream of chat messages.
package live

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/AbiPatti/hype-clip/internal/chat"
	"github.com/AbiPatti/hype-clip/internal/config"
	"github.com/AbiPatti/hype-clip/internal/twitch"
	"github.com/AbiPatti/hype-clip/internal/twitch/eventsub"
)

type Source struct {
	// OnConnection, if set before Run, reports when chat starts and stops flowing.
	OnConnection func(up bool)

	helix    *twitch.Helix
	tokens   *twitch.TokenSource
	channels []twitch.User
	log      *slog.Logger
}

// UnknownChannelError means Twitch has no channel with this name.
type UnknownChannelError struct{ Login string }

func (e *UnknownChannelError) Error() string {
	return fmt.Sprintf("Twitch has no channel named %q", e.Login)
}

// Login loads the login saved by cmd/auth.
func Login(cfg config.Config) (*twitch.Helix, *twitch.TokenSource, error) {
	if err := cfg.RequireTwitch(); err != nil {
		return nil, nil, err
	}
	oauth := &twitch.OAuth{
		ClientID:     cfg.TwitchClientID,
		ClientSecret: cfg.TwitchClientSecret,
		RedirectURI:  cfg.TwitchRedirectURI,
	}
	tokens, err := twitch.NewTokenSource(oauth, cfg.TokenPath)
	if err != nil {
		return nil, nil, err
	}
	return &twitch.Helix{ClientID: cfg.TwitchClientID, Tokens: tokens}, tokens, nil
}

// Open loads the saved login and resolves the channel names, failing if any doesn't exist.
func Open(ctx context.Context, cfg config.Config, logins []string, log *slog.Logger) (*Source, error) {
	helix, tokens, err := Login(cfg)
	if err != nil {
		return nil, err
	}

	users, err := helix.UsersByLogin(ctx, logins)
	if err != nil {
		return nil, fmt.Errorf("look up channels: %w", err)
	}
	for _, l := range logins {
		if !slices.ContainsFunc(users, func(u twitch.User) bool { return u.Login == l }) {
			return nil, &UnknownChannelError{Login: l}
		}
	}
	return &Source{helix: helix, tokens: tokens, channels: users, log: log}, nil
}

// Run delivers chat to onChat, one message at a time, until ctx ends (nil) or the login or a
// subscription is rejected for good. onChat isn't called again after Run returns.
func (s *Source) Run(ctx context.Context, onChat func(chat.Message)) error {
	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	go func() {
		if err := s.tokens.KeepValid(runCtx, s.log); err != nil {
			cancel(fmt.Errorf("the Twitch login expired, run cmd/auth again: %w", err))
		}
	}()

	client := &eventsub.Client{Logger: s.log, Subscribe: s.subscribe, OnChat: onChat, OnConnection: s.OnConnection}
	err := client.Run(runCtx)
	if ctx.Err() != nil {
		return nil
	}
	if cause := context.Cause(runCtx); cause != nil {
		return cause
	}
	return err
}

func (s *Source) subscribe(ctx context.Context, sessionID string) error {
	userID, _ := s.tokens.User()
	for _, ch := range s.channels {
		_, err := s.helix.SubscribeChatMessages(ctx, sessionID, ch.ID, userID)
		if err == nil {
			continue
		}
		err = fmt.Errorf("%s: %w", ch.Login, err)
		// Only auth failures are final. A 400 can just mean the session dropped before we subscribed.
		var apiErr *twitch.APIError
		if errors.As(err, &apiErr) && (apiErr.Status == http.StatusUnauthorized || apiErr.Status == http.StatusForbidden) {
			return eventsub.Permanent(err)
		}
		return err
	}
	return nil
}

// ParseLogins splits a comma-separated channel list, dropping blanks and repeats.
func ParseLogins(s string) []string {
	var out []string
	for _, l := range strings.Split(s, ",") {
		l = strings.ToLower(strings.TrimSpace(l))
		if l != "" && !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out
}

// Channels are the resolved channels being watched.
func (s *Source) Channels() []twitch.User { return s.channels }
