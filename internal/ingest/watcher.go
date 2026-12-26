package ingest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/twitchtv/twirp"

	"github.com/AbiPatti/hype-clip/internal/chat"
	"github.com/AbiPatti/hype-clip/internal/emotes"
	"github.com/AbiPatti/hype-clip/internal/live"
	"github.com/AbiPatti/hype-clip/internal/twitch"
	"github.com/AbiPatti/hype-clip/rpc/ingestpb"
)

const (
	maxChannels = 20
	// Listening starts without the emotes that take longer than this.
	emoteTimeout = 6 * time.Second
)

var loginShape = regexp.MustCompile(`^[a-z0-9_]{1,25}$`)

// Source is a stream of chat from fixed channels. *live.Source implements it.
type Source interface {
	Channels() []twitch.User
	Run(ctx context.Context, onChat func(chat.Message)) error
}

// Watcher fills a Buffer from whichever channels are chosen. It implements ingestpb.IngestService.
type Watcher struct {
	Buffer *Buffer
	Log    *slog.Logger
	// Open finds the channels. onConnection must be told when chat starts and stops flowing.
	Open func(ctx context.Context, logins []string, onConnection func(up bool)) (Source, error)
	// Emotes loads a channel's third-party emotes.
	Emotes func(ctx context.Context, channelID string) (emotes.Set, error)

	ctx context.Context // ends listening

	change sync.Mutex // one change at a time
	stop   func()     // ends the current stream and waits for it; nil when stopped

	mu       sync.Mutex
	watching []string
	problem  string
}

// Start must be called first. Listening stops when ctx ends; Stop waits for that.
func (w *Watcher) Start(ctx context.Context) { w.ctx = ctx }

// Stop ends listening.
func (w *Watcher) Stop() {
	w.change.Lock()
	defer w.change.Unlock()
	w.end()
}

func (w *Watcher) end() {
	if w.stop != nil {
		w.stop()
		w.stop = nil
	}
	w.set(nil, "")
}

func (w *Watcher) set(channels []string, problem string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.watching, w.problem = channels, problem
}

func (w *Watcher) GetWatching(context.Context, *ingestpb.GetWatchingRequest) (*ingestpb.Watching, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return &ingestpb.Watching{Channels: w.watching, Problem: w.problem}, nil
}

func (w *Watcher) SetChannels(ctx context.Context, r *ingestpb.SetChannelsRequest) (*ingestpb.Watching, error) {
	logins := live.ParseLogins(strings.Join(r.Channels, ","))
	if len(logins) > maxChannels {
		return nil, twirp.InvalidArgumentError("channels", fmt.Sprintf("can't be more than %d", maxChannels))
	}
	for _, l := range logins {
		if !loginShape.MatchString(l) {
			return nil, twirp.InvalidArgument.Error(fmt.Sprintf("%q is not a Twitch channel name", l))
		}
	}
	slices.Sort(logins)

	w.change.Lock()
	defer w.change.Unlock()
	if w.ctx.Err() != nil {
		return nil, twirp.Unavailable.Error("shutting down")
	}
	now, _ := w.GetWatching(ctx, nil)
	if slices.Equal(now.Channels, logins) {
		return now, nil
	}
	if len(logins) == 0 {
		w.end()
		w.Log.Info("stopped listening")
		return w.GetWatching(ctx, nil)
	}

	// Everything slow or likely to fail comes before the current stream is touched.
	src, err := w.Open(ctx, logins, func(up bool) { w.Buffer.SetConnected(up, time.Now()) })
	if err != nil {
		var unknown *live.UnknownChannelError
		if errors.As(err, &unknown) {
			return nil, twirp.NotFound.Error(err.Error())
		}
		return nil, twirp.Unavailable.Error(err.Error())
	}
	sets := w.emotes(ctx, src.Channels())

	// The old stream has to end first, or its last messages would be counted for the wrong channels.
	w.end()
	w.Buffer.SetChannels(logins)
	runCtx, cancel := context.WithCancel(w.ctx)
	done := make(chan struct{})
	w.set(logins, "")
	go func() {
		defer close(done)
		err := src.Run(runCtx, func(m chat.Message) {
			sets[m.ChannelLogin].Tag(&m)
			w.Buffer.Add(m)
		})
		if err != nil && runCtx.Err() == nil {
			w.Log.Error("stopped listening", "err", err)
			w.set(nil, err.Error())
		}
	}()
	w.stop = func() {
		cancel()
		<-done
	}
	w.Log.Info("listening", "channels", logins)
	return w.GetWatching(ctx, nil)
}

func (w *Watcher) emotes(ctx context.Context, channels []twitch.User) map[string]emotes.Set {
	ctx, cancel := context.WithTimeout(ctx, emoteTimeout)
	defer cancel()
	sets := map[string]emotes.Set{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, ch := range channels {
		wg.Go(func() {
			set, err := w.Emotes(ctx, ch.ID)
			if err != nil {
				w.Log.Warn("some emotes unavailable", "channel", ch.Login, "err", err)
			}
			mu.Lock()
			defer mu.Unlock()
			sets[ch.Login] = set
		})
	}
	wg.Wait()
	return sets
}
