package twitch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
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

// Clip is a finished clip as Twitch describes it.
type Clip struct {
	ID           string    `json:"id"`
	URL          string    `json:"url"`
	EmbedURL     string    `json:"embed_url"`
	ThumbnailURL string    `json:"thumbnail_url"`
	CreatorID    string    `json:"creator_id"`
	Title        string    `json:"title"`
	Duration     float64   `json:"duration"` // seconds
	CreatedAt    time.Time `json:"created_at"`
	Views        int       `json:"view_count"`
	VideoID      string    `json:"video_id"` // the past broadcast it was cut from, "" once that is gone
	// VODOffset is where in that broadcast the clip ends, in seconds. Twitch's docs say "starts", but
	// 30 and 60 second clips both have offsets a few seconds after the moment they were created.
	VODOffset *int `json:"vod_offset"`
}

// CreateClip asks Twitch to clip a live channel. The clip ends about 5 seconds after the call and
// lasts length (5 to 60 seconds). It returns an ID at once, but the clip only exists once ClipsByID
// finds it. Each call makes a new clip, so repeating one after a timeout can make two.
func (h *Helix) CreateClip(ctx context.Context, broadcasterID, title string, length time.Duration) (id string, err error) {
	q := url.Values{
		"broadcaster_id": {broadcasterID},
		"title":          {title},
		"duration":       {strconv.FormatFloat(length.Seconds(), 'f', 1, 64)},
	}
	var resp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := h.do(ctx, http.MethodPost, "/clips", q, nil, &resp); err != nil {
		return "", err
	}
	if len(resp.Data) == 0 || resp.Data[0].ID == "" {
		return "", errors.New("twitch: empty create clip response")
	}
	return resp.Data[0].ID, nil
}

// ClipsByID leaves out clips that don't exist (yet).
func (h *Helix) ClipsByID(ctx context.Context, ids ...string) ([]Clip, error) {
	return h.clips(ctx, url.Values{"id": ids})
}

// ClipsBetween returns up to 100 of a channel's clips created in a time range, by anyone.
func (h *Helix) ClipsBetween(ctx context.Context, broadcasterID string, from, to time.Time) ([]Clip, error) {
	return h.clips(ctx, url.Values{
		"broadcaster_id": {broadcasterID},
		"started_at":     {from.UTC().Format(time.RFC3339)},
		"ended_at":       {to.UTC().Format(time.RFC3339)},
		"first":          {"100"},
	})
}

// AllClipsBetween is ClipsBetween without the limit of 100. Following Twitch's page cursor repeats some
// clips and skips others, so this asks for time ranges short enough to fit on one page instead.
func (h *Helix) AllClipsBetween(ctx context.Context, broadcasterID string, from, to time.Time) ([]Clip, error) {
	clips, err := h.ClipsBetween(ctx, broadcasterID, from, to)
	if err != nil {
		return nil, err
	}
	half := to.Sub(from) / 2
	// The longer the range, the more clips are missing from the answer, long before it reaches 100.
	if len(clips) < 25 || half < time.Minute {
		return clips, nil
	}
	older, err := h.AllClipsBetween(ctx, broadcasterID, from, from.Add(half))
	if err != nil {
		return nil, err
	}
	newer, err := h.AllClipsBetween(ctx, broadcasterID, from.Add(half), to)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	return slices.DeleteFunc(slices.Concat(clips, older, newer), func(c Clip) bool {
		again := seen[c.ID]
		seen[c.ID] = true
		return again
	}), nil
}

// Video is a past broadcast.
type Video struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"` // when the broadcast started
}

// Broadcasts returns a channel's most recent past broadcasts, up to 100. Twitch deletes them after
// 7 to 60 days.
func (h *Helix) Broadcasts(ctx context.Context, userID string) ([]Video, error) {
	var resp struct {
		Data []Video `json:"data"`
	}
	q := url.Values{"user_id": {userID}, "type": {"archive"}, "first": {"100"}}
	err := h.do(ctx, http.MethodGet, "/videos", q, nil, &resp)
	return resp.Data, err
}

func (h *Helix) clips(ctx context.Context, q url.Values) ([]Clip, error) {
	var resp struct {
		Data []Clip `json:"data"`
	}
	err := h.do(ctx, http.MethodGet, "/clips", q, nil, &resp)
	return resp.Data, err
}
