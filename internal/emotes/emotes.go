// Package emotes recognizes 7TV, BetterTTV and FrankerFaceZ emotes, which Twitch delivers as plain text.
package emotes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
)

type item struct {
	ID   json.RawMessage `json:"id"` // string or number, depending on the provider
	Name string          `json:"name"`
	Code string          `json:"code"` // BetterTTV's word for name
}

// provider paths: the first is global, the second takes a Twitch user ID.
type provider struct {
	name   string
	base   string
	paths  [2]string
	decode func([]byte) ([]item, error)
}

var providers = []provider{
	{"7tv", "https://7tv.io", [2]string{"/v3/emote-sets/global", "/v3/users/twitch/%s"}, decode7TV},
	{"bttv", "https://api.betterttv.net", [2]string{"/3/cached/emotes/global", "/3/cached/users/twitch/%s"}, decodeBTTV},
	{"ffz", "https://api.frankerfacez.com", [2]string{"/v1/set/global", "/v1/room/id/%s"}, decodeFFZ},
}

var client = &http.Client{Timeout: 10 * time.Second}

// Set maps emote names to "provider:id". A nil Set recognizes nothing.
type Set map[string]string

// Load fetches the global emotes plus one channel's own. A provider being down only costs its
// emotes: the returned Set is usable even when err is non-nil.
func Load(ctx context.Context, channelID string) (Set, error) {
	return load(ctx, channelID, providers)
}

func load(ctx context.Context, channelID string, providers []provider) (Set, error) {
	type result struct {
		provider string
		items    []item
		err      error
	}
	results := make(chan result)
	for _, p := range providers {
		for _, path := range p.paths {
			if strings.Contains(path, "%s") {
				path = fmt.Sprintf(path, channelID)
			}
			go func() {
				items, err := fetch(ctx, p.base+path, p.decode)
				if err != nil {
					err = fmt.Errorf("%s: %w", p.name, err)
				}
				results <- result{p.name, items, err}
			}()
		}
	}

	set := Set{}
	var errs []error
	for range len(providers) * 2 {
		r := <-results
		errs = append(errs, r.err)
		for _, it := range r.items {
			name := it.Name
			if name == "" {
				name = it.Code
			}
			set[name] = r.provider + ":" + strings.Trim(string(it.ID), `"`)
		}
	}
	return set, errors.Join(errs...)
}

func fetch(ctx context.Context, url string, decode func([]byte) ([]item, error)) ([]item, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil // the channel doesn't use this provider
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New(resp.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	return decode(raw)
}

func decode7TV(raw []byte) ([]item, error) {
	var v struct {
		Emotes   []item `json:"emotes"`
		EmoteSet struct {
			Emotes []item `json:"emotes"`
		} `json:"emote_set"`
	}
	err := json.Unmarshal(raw, &v)
	return append(v.Emotes, v.EmoteSet.Emotes...), err
}

func decodeBTTV(raw []byte) ([]item, error) {
	if len(raw) > 0 && raw[0] == '[' {
		var global []item
		err := json.Unmarshal(raw, &global)
		return global, err
	}
	var v struct {
		Channel []item `json:"channelEmotes"`
		Shared  []item `json:"sharedEmotes"`
	}
	err := json.Unmarshal(raw, &v)
	return append(v.Channel, v.Shared...), err
}

func decodeFFZ(raw []byte) ([]item, error) {
	var v struct {
		Sets map[string]struct {
			Emoticons []item `json:"emoticons"`
		} `json:"sets"`
	}
	err := json.Unmarshal(raw, &v)
	var out []item
	for _, s := range v.Sets {
		out = append(out, s.Emoticons...)
	}
	return out, err
}

// Tag adds the third-party emotes found in m's text to m.Emotes.
func (s Set) Tag(m *chat.Message) {
	for _, word := range strings.Fields(m.Text) {
		if id, ok := s[word]; ok {
			m.Emotes = append(m.Emotes, chat.Emote{ID: id, Name: word})
		}
	}
}
