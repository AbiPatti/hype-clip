package twitch

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func newHelix(t *testing.T, h http.HandlerFunc) *Helix {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	path := filepath.Join(t.TempDir(), "token.json")
	if err := SaveToken(path, &Token{AccessToken: "old", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	tokens, err := NewTokenSource(&OAuth{}, path)
	if err != nil {
		t.Fatal(err)
	}
	return &Helix{Tokens: tokens, BaseURL: srv.URL}
}

func TestCreateClipRequest(t *testing.T) {
	h := newHelix(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != "POST" || r.URL.Path != "/clips" || q.Get("broadcaster_id") != "42" || q.Get("duration") != "32.5" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		w.WriteHeader(http.StatusAccepted)
		w.Write([]byte(`{"data":[{"id":"Abc","edit_url":"x"}]}`))
	})
	id, err := h.CreateClip(t.Context(), "42", "title", 32500*time.Millisecond)
	if err != nil || id != "Abc" {
		t.Errorf("got %q, %v", id, err)
	}
}

func TestRateLimitCarriesResetTime(t *testing.T) {
	h := newHelix(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Ratelimit-Reset", "1800000000")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	_, err := h.CreateClip(t.Context(), "42", "", time.Minute)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.RetryAt.Unix() != 1800000000 {
		t.Errorf("got %#v", err)
	}
}

// Another of our programs refreshed the shared login, so the file is newer than what we hold.
func TestRefreshedByAnotherProcess(t *testing.T) {
	h := newHelix(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer new" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"data":[{"id":"Abc"}]}`))
	})
	if err := SaveToken(h.Tokens.path, &Token{AccessToken: "new", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.CreateClip(t.Context(), "42", "", time.Minute); err != nil {
		t.Error(err)
	}
}
