package twitch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

const helixBaseURL = "https://api.twitch.tv/helix"

// Helix calls Twitch's REST API with a user token.
type Helix struct {
	ClientID string
	Tokens   *TokenSource
	HTTP     *http.Client
	BaseURL  string // defaults to the real API; tests point it at a fake
}

func (h *Helix) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
	}

	base := h.BaseURL
	if base == "" {
		base = helixBaseURL
	}
	u := base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	client := h.HTTP
	if client == nil {
		client = defaultHTTP
	}

	// One retry after a 401: the token can be revoked or expire early, and a refresh fixes that.
	for attempt := 0; ; attempt++ {
		tok, err := h.Tokens.Token(ctx)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Client-Id", h.ClientID)
		req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}

		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			resp.Body.Close()
			if err := h.Tokens.Refresh(ctx); err != nil {
				return err
			}
			continue
		}
		if resp.StatusCode >= 300 {
			err := readAPIError(resp)
			resp.Body.Close()
			return err
		}
		if out != nil {
			err = json.NewDecoder(resp.Body).Decode(out)
		}
		resp.Body.Close()
		return err
	}
}

type User struct {
	ID              string `json:"id"`
	Login           string `json:"login"`
	DisplayName     string `json:"display_name"`
	ProfileImageURL string `json:"profile_image_url"`
}

// UsersByLogin resolves channel names to users. Unknown logins are silently left out of the result.
func (h *Helix) UsersByLogin(ctx context.Context, logins []string) ([]User, error) {
	if len(logins) > 100 {
		return nil, errors.New("twitch: at most 100 logins per request")
	}
	q := url.Values{}
	for _, l := range logins {
		q.Add("login", strings.ToLower(strings.TrimSpace(l)))
	}
	var resp struct {
		Data []User `json:"data"`
	}
	if err := h.do(ctx, http.MethodGet, "/users", q, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Data, nil
}

type Subscription struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Type    string `json:"type"`
	Version string `json:"version"`
	Cost    int    `json:"cost"`
}

// SubscribeChatMessages delivers broadcasterID's chat to the given EventSub WebSocket session,
// read as userID (the token's owner).
func (h *Helix) SubscribeChatMessages(ctx context.Context, sessionID, broadcasterID, userID string) (*Subscription, error) {
	body := map[string]any{
		"type":    "channel.chat.message",
		"version": "1",
		"condition": map[string]string{
			"broadcaster_user_id": broadcasterID,
			"user_id":             userID,
		},
		"transport": map[string]string{
			"method":     "websocket",
			"session_id": sessionID,
		},
	}
	var resp struct {
		Data []Subscription `json:"data"`
	}
	if err := h.do(ctx, http.MethodPost, "/eventsub/subscriptions", nil, body, &resp); err != nil {
		return nil, err
	}
	if len(resp.Data) == 0 {
		return nil, fmt.Errorf("twitch: empty subscription response")
	}
	return &resp.Data[0], nil
}
