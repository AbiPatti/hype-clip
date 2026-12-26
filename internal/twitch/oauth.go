// Package twitch is a small client for the parts of Twitch's OAuth and Helix APIs HypeClip uses.
package twitch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	authorizeURL = "https://id.twitch.tv/oauth2/authorize"
	tokenURL     = "https://id.twitch.tv/oauth2/token"
	validateURL  = "https://id.twitch.tv/oauth2/validate"
)

// Scopes requested at login. user:read:chat lets EventSub deliver any channel's chat to this
// user; clips:edit lets us create clips as this user.
var Scopes = []string{"user:read:chat", "clips:edit"}

var ErrInvalidToken = errors.New("twitch: token is invalid or revoked")

var defaultHTTP = &http.Client{Timeout: 10 * time.Second}

type Token struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	Scopes       []string  `json:"scopes"`
	ExpiresAt    time.Time `json:"expires_at"`
	UserID       string    `json:"user_id"`
	Login        string    `json:"login"`
}

func (t *Token) expiresWithin(d time.Duration) bool { return time.Until(t.ExpiresAt) < d }

// OAuth implements the authorization code flow for a confidential client.
type OAuth struct {
	ClientID     string
	ClientSecret string
	RedirectURI  string
	HTTP         *http.Client
}

func (o *OAuth) client() *http.Client {
	if o.HTTP != nil {
		return o.HTTP
	}
	return defaultHTTP
}

// AuthCodeURL is the Twitch consent page. state is echoed back on the redirect and must be
// checked there, so another site can't feed us an authorization code of its own.
func (o *OAuth) AuthCodeURL(state string) string {
	v := url.Values{
		"client_id":     {o.ClientID},
		"redirect_uri":  {o.RedirectURI},
		"response_type": {"code"},
		"scope":         {strings.Join(Scopes, " ")},
		"state":         {state},
	}
	return authorizeURL + "?" + v.Encode()
}

func (o *OAuth) Exchange(ctx context.Context, code string) (*Token, error) {
	return o.postToken(ctx, url.Values{
		"grant_type":   {"authorization_code"},
		"code":         {code},
		"redirect_uri": {o.RedirectURI},
	})
}

func (o *OAuth) Refresh(ctx context.Context, refreshToken string) (*Token, error) {
	return o.postToken(ctx, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	})
}

func (o *OAuth) postToken(ctx context.Context, form url.Values) (*Token, error) {
	form.Set("client_id", o.ClientID)
	form.Set("client_secret", o.ClientSecret)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := o.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, readAPIError(resp)
	}

	var body struct {
		AccessToken  string   `json:"access_token"`
		RefreshToken string   `json:"refresh_token"`
		ExpiresIn    int      `json:"expires_in"`
		Scope        []string `json:"scope"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("decode token response: %w", err)
	}
	return &Token{
		AccessToken:  body.AccessToken,
		RefreshToken: body.RefreshToken,
		Scopes:       body.Scope,
		ExpiresAt:    time.Now().Add(time.Duration(body.ExpiresIn) * time.Second),
	}, nil
}

type Validation struct {
	ClientID  string   `json:"client_id"`
	Login     string   `json:"login"`
	UserID    string   `json:"user_id"`
	Scopes    []string `json:"scopes"`
	ExpiresIn int      `json:"expires_in"`
}

// Validate asks Twitch whether a token is still good. Twitch requires apps to do this
// on startup and hourly, because tokens can be revoked at any time.
func (o *OAuth) Validate(ctx context.Context, accessToken string) (*Validation, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, validateURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "OAuth "+accessToken)

	resp, err := o.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, ErrInvalidToken
	}
	if resp.StatusCode != http.StatusOK {
		return nil, readAPIError(resp)
	}

	var v Validation
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		return nil, fmt.Errorf("decode validation: %w", err)
	}
	return &v, nil
}

type APIError struct {
	Status  int
	Message string
	// RetryAt is when a rate-limited app may call again. Zero for other errors.
	RetryAt time.Time
}

func (e *APIError) Error() string { return fmt.Sprintf("twitch: %d %s", e.Status, e.Message) }

func readAPIError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	msg := strings.TrimSpace(string(raw))
	var body struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &body) == nil && body.Message != "" {
		msg = body.Message
	}
	apiErr := &APIError{Status: resp.StatusCode, Message: msg}
	if resp.StatusCode == http.StatusTooManyRequests {
		if sec, err := strconv.ParseInt(resp.Header.Get("Ratelimit-Reset"), 10, 64); err == nil {
			apiErr.RetryAt = time.Unix(sec, 0)
		}
	}
	return apiErr
}
