// Package config loads runtime settings from the environment, with a local .env file as fallback.
package config

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/joho/godotenv"
)

type Config struct {
	TwitchClientID     string
	TwitchClientSecret string
	TwitchRedirectURI  string
	// TokenPath is where the OAuth token from `cmd/auth` is stored between runs.
	TokenPath string
	// DataDir holds recorded chat. It can point at another drive.
	DataDir   string
	RedisAddr string
}

func Load() (Config, error) {
	// godotenv never overrides variables that are already set, so real env vars win over .env.
	if err := godotenv.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return Config{}, fmt.Errorf("load .env: %w", err)
	}

	c := Config{
		TwitchClientID:     os.Getenv("TWITCH_CLIENT_ID"),
		TwitchClientSecret: os.Getenv("TWITCH_CLIENT_SECRET"),
		TwitchRedirectURI:  getenv("TWITCH_REDIRECT_URI", "http://localhost:3000/callback"),
		TokenPath:          getenv("HYPECLIP_TOKEN_PATH", ".hypeclip/token.json"),
		DataDir:            getenv("HYPECLIP_DATA_DIR", "data"),
		RedisAddr:          getenv("REDIS_ADDR", "127.0.0.1:6379"),
	}

	var missing []string
	if c.TwitchClientID == "" {
		missing = append(missing, "TWITCH_CLIENT_ID")
	}
	if c.TwitchClientSecret == "" {
		missing = append(missing, "TWITCH_CLIENT_SECRET")
	}
	if len(missing) > 0 {
		return Config{}, fmt.Errorf("missing required env: %s", strings.Join(missing, ", "))
	}
	return c, nil
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
