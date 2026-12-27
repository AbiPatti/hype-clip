package replay

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/AbiPatti/hype-clip/internal/emotes"
	"github.com/AbiPatti/hype-clip/internal/twitch"
)

// ViewerClip is a clip somebody made of a recorded stream. Start and End are when it was live.
type ViewerClip struct {
	ID      string    `json:"id"`
	URL     string    `json:"url"`
	Title   string    `json:"title"`
	Creator string    `json:"creator_id"`
	Views   int       `json:"views"`
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
}

// manyChannels is how many recorded channels someone must have clipped to be left out. The recordings
// are a few hours long, so that is a clipping service or a bot at work, not a viewer reacting.
const manyChannels = 3

// Viewers returns the clips made by people who were watching, by channel.
func (l *Labels) Viewers() map[string][]ViewerClip {
	clipped := map[string]map[string]bool{}
	for channel, clips := range l.Clips {
		for _, c := range clips {
			if clipped[c.Creator] == nil {
				clipped[c.Creator] = map[string]bool{}
			}
			clipped[c.Creator][channel] = true
		}
	}
	out := map[string][]ViewerClip{}
	for channel, clips := range l.Clips {
		for _, c := range clips {
			if len(clipped[c.Creator]) < manyChannels {
				out[channel] = append(out[channel], c)
			}
		}
	}
	return out
}

// Labels is what a recording is graded with. It is saved because Twitch deletes past broadcasts, after
// which clips can no longer be placed in time, and because emote sets change.
type Labels struct {
	FetchedAt time.Time               `json:"fetched_at"`
	Clips     map[string][]ViewerClip `json:"clips"`  // by channel
	Emotes    map[string]emotes.Set   `json:"emotes"` // by channel

	mu sync.Mutex // guards the maps while channels are fetched side by side
}

// ErrNoLabels means nothing was fetched yet.
var ErrNoLabels = errors.New("no viewer clips saved yet; run: go run ./cmd/replay -fetch")

func NewLabels() *Labels {
	return &Labels{Clips: map[string][]ViewerClip{}, Emotes: map[string]emotes.Set{}}
}

// Count is how many clips are saved.
func (l *Labels) Count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, c := range l.Clips {
		n += len(c)
	}
	return n
}

func (l *Labels) HasEmotes(channel string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.Emotes[channel] != nil
}

func (l *Labels) SetEmotes(channel string, set emotes.Set) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.Emotes[channel] = set
}

func labelsPath(dir string) string { return filepath.Join(dir, "labels", "viewer-clips.json") }

// LoadLabels reads what FetchLabels saved.
func LoadLabels(dir string) (*Labels, error) {
	raw, err := os.ReadFile(labelsPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoLabels
	}
	if err != nil {
		return nil, err
	}
	l := NewLabels()
	if err := json.Unmarshal(raw, l); err != nil {
		return nil, fmt.Errorf("%s: %w", labelsPath(dir), err)
	}
	return l, nil
}

// Save replaces the file in one step, so a crash can't leave half of it.
func (l *Labels) Save(dir string) error {
	l.FetchedAt = time.Now()
	raw, err := json.MarshalIndent(l, "", " ")
	if err != nil {
		return err
	}
	path := labelsPath(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", raw, 0o644); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// Twitch is the part of the API that finds viewer clips. *twitch.Helix implements it.
type Twitch interface {
	AllClipsBetween(ctx context.Context, broadcasterID string, from, to time.Time) ([]twitch.Clip, error)
	Broadcasts(ctx context.Context, userID string) ([]twitch.Video, error)
}

// Fetch adds the viewer clips of a recorded channel to l. Clips saved earlier are kept even if Twitch
// no longer has them. Channels can be fetched side by side. It returns how many clips can't be placed because their broadcast is gone.
func (l *Labels) Fetch(ctx context.Context, tw Twitch, c *Channel) (unplaced int, err error) {
	first, last := time.Unix(c.First, 0), time.Unix(c.Last+1, 0)
	videos, err := tw.Broadcasts(ctx, c.ID)
	if err != nil {
		return 0, err
	}
	began := map[string]time.Time{}
	for _, v := range videos {
		began[v.ID] = v.CreatedAt
	}
	// Up to now, because people also clip a past broadcast days later.
	clips, err := tw.AllClipsBetween(ctx, c.ID, first, time.Now())
	if err != nil {
		return 0, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	byID := map[string]ViewerClip{}
	for _, v := range l.Clips[c.Name] {
		byID[v.ID] = v
	}
	for _, x := range clips {
		start, ok := began[x.VideoID]
		if !ok || x.VODOffset == nil {
			if _, known := byID[x.ID]; !known && x.CreatedAt.Before(last) {
				unplaced++
			}
			continue
		}
		end := start.Add(time.Duration(*x.VODOffset) * time.Second)
		v := ViewerClip{ID: x.ID, URL: x.URL, Title: x.Title, Creator: x.CreatorID, Views: x.Views,
			Start: end.Add(-time.Duration(x.Duration * float64(time.Second))), End: end}
		if v.Start.Before(first) || v.End.After(last) {
			continue
		}
		byID[v.ID] = v
	}
	out := make([]ViewerClip, 0, len(byID))
	for _, v := range byID {
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b ViewerClip) int {
		return cmp.Or(a.Start.Compare(b.Start), a.End.Compare(b.End), strings.Compare(a.ID, b.ID))
	})
	l.Clips[c.Name] = out
	return unplaced, nil
}
