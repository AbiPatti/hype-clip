// Package replay runs recorded chat through the scoring engine at full speed and grades what it picks
// against the moments real viewers clipped.
package replay

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
	"github.com/AbiPatti/hype-clip/internal/emotes"
	"github.com/AbiPatti/hype-clip/internal/record"
	"github.com/AbiPatti/hype-clip/internal/score"
)

// Channel is everything recorded of one channel. Time without recording counts as silence only if it
// is shorter than score.Config.Break; anything longer is skipped, as it would be live.
type Channel struct {
	Name     string
	ID       string
	Messages int
	First    int64 // first and last second with a message, in Unix seconds
	Last     int64

	seconds [][]chat.Message // index 0 is First
}

// Length is how long the channel was recorded.
func (c *Channel) Length() time.Duration { return time.Duration(c.Last-c.First+1) * time.Second }

// Load reads every recording under dir, or only the named channels. sets are the emotes to recognize,
// by channel.
func Load(ctx context.Context, dir string, names []string, sets map[string]emotes.Set) ([]*Channel, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*", "????-??-??.jsonl")) // sorted, so oldest day first
	if err != nil {
		return nil, err
	}
	days := map[string][]string{}
	for _, f := range files {
		name := filepath.Base(filepath.Dir(f))
		days[name] = append(days[name], f)
	}
	if len(days) == 0 {
		return nil, fmt.Errorf("no recordings in %s; run cmd/record first", dir)
	}
	if len(names) == 0 {
		for name := range days {
			names = append(names, name)
		}
	}
	slices.Sort(names)

	out := make([]*Channel, len(names))
	errs := make([]error, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		if days[name] == nil {
			return nil, fmt.Errorf("no recordings of %s in %s", name, dir)
		}
		wg.Go(func() { out[i], errs[i] = loadChannel(ctx, name, days[name], sets[name]) })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(out, func(c *Channel) bool { return c.Messages == 0 }), nil
}

func loadChannel(ctx context.Context, name string, files []string, set emotes.Set) (*Channel, error) {
	c := &Channel{Name: name}
	for _, path := range files {
		_, err := record.ReadFile(path, func(m chat.Message) error {
			sec := m.ReceivedAt.Unix()
			if c.Messages == 0 {
				c.First, c.ID = sec, m.ChannelID
			}
			// A clock corrected backwards mid-recording must not reorder time.
			sec = max(sec, c.First+int64(len(c.seconds))-1, c.First)
			for int64(len(c.seconds)) <= sec-c.First {
				c.seconds = append(c.seconds, nil)
			}
			set.Tag(&m)
			c.seconds[sec-c.First] = append(c.seconds[sec-c.First], m)
			c.Messages++
			c.Last = sec
			return ctx.Err()
		})
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	return c, nil
}

// Score runs the real engine over the channel and returns every sample it produced.
func (c *Channel) Score(ctx context.Context, cfg score.Config, store score.Store) ([]score.Sample, error) {
	engine := score.NewEngine(cfg, store)
	out := make([]score.Sample, 0, len(c.seconds))
	quiet := 0
	for i, msgs := range c.seconds {
		if quiet++; len(msgs) > 0 {
			quiet = 0
		}
		// Past a break nothing can fire until chat returns.
		if quiet > cfg.Break {
			continue
		}
		s, err := engine.Score(ctx, score.Second{Unix: c.First + int64(i), Channels: []string{c.Name}, Messages: msgs})
		if err != nil {
			return nil, err
		}
		out = append(out, s...)
	}
	return out, ctx.Err()
}
