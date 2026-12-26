package clipper

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/AbiPatti/hype-clip/internal/twitch"
)

// DryRun stands in for Twitch and says yes to everything.
type DryRun struct{ made atomic.Int64 }

func (d *DryRun) UsersByLogin(_ context.Context, logins []string) ([]twitch.User, error) {
	return []twitch.User{{ID: "0", Login: logins[0]}}, nil
}

func (d *DryRun) CreateClip(context.Context, string, string, time.Duration) (string, error) {
	return fmt.Sprintf("DryRun%d", d.made.Add(1)), nil
}

func (d *DryRun) ClipsByID(_ context.Context, ids ...string) ([]twitch.Clip, error) {
	return []twitch.Clip{{ID: ids[0], URL: "(dry run, no clip was made)"}}, nil
}

func (d *DryRun) ClipsBetween(context.Context, string, time.Time, time.Time) ([]twitch.Clip, error) {
	return nil, nil
}
