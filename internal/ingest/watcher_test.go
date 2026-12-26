package ingest

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/twitchtv/twirp"

	"github.com/AbiPatti/hype-clip/internal/chat"
	"github.com/AbiPatti/hype-clip/internal/emotes"
	"github.com/AbiPatti/hype-clip/internal/live"
	"github.com/AbiPatti/hype-clip/internal/twitch"
	"github.com/AbiPatti/hype-clip/rpc/ingestpb"
)

// chatty sends one message a second from each channel.
type chatty struct {
	logins []string
	onConn func(bool)
	fail   chan error
}

func (c *chatty) Channels() (out []twitch.User) {
	for _, l := range c.logins {
		out = append(out, twitch.User{ID: l, Login: l})
	}
	return out
}

func (c *chatty) Run(ctx context.Context, onChat func(chat.Message)) error {
	c.onConn(true)
	defer c.onConn(false)
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-c.fail:
			return err
		case <-time.After(time.Second):
			for _, l := range c.logins {
				onChat(chat.Message{ChannelLogin: l, ReceivedAt: time.Now()})
			}
		}
	}
}

func TestChangingChannels(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		buf := NewBuffer(nil, time.Now())
		var current *chatty
		w := &Watcher{Buffer: buf, Log: slog.New(slog.DiscardHandler),
			Emotes: func(context.Context, string) (emotes.Set, error) { return nil, nil },
			Open: func(_ context.Context, logins []string, onConn func(bool)) (Source, error) {
				if slices.Contains(logins, "nobody") {
					return nil, &live.UnknownChannelError{Login: "nobody"}
				}
				current = &chatty{logins: logins, onConn: onConn, fail: make(chan error)}
				return current, nil
			}}
		w.Start(t.Context())
		choose := func(names ...string) (*ingestpb.Watching, error) {
			return w.SetChannels(t.Context(), &ingestpb.SetChannelsRequest{Channels: names})
		}
		wait := func() {
			for range 11 { // seconds are closed as they end, like Sender does
				time.Sleep(500 * time.Millisecond)
				synctest.Wait()
				buf.Close(time.Now())
			}
		}

		if got, err := choose("B", "a", "b"); err != nil || !slices.Equal(got.Channels, []string{"a", "b"}) {
			t.Fatalf("got %v, %v", got, err)
		}
		wait()
		before := current
		for name, code := range map[string]twirp.ErrorCode{"nobody": twirp.NotFound, "not a name": twirp.InvalidArgument} {
			_, err := choose("a", name)
			var te twirp.Error
			if !errors.As(err, &te) || te.Code() != code {
				t.Errorf("%s: %v", name, err)
			}
		}
		if got, _ := choose("a", "b"); len(got.Channels) != 2 || current != before {
			t.Error("a refused or repeated choice disturbed the stream")
		}
		if _, err := choose("c"); err != nil {
			t.Fatal(err)
		}
		wait()
		if got, err := choose(); err != nil || len(got.Channels) != 0 {
			t.Errorf("stop: %v, %v", got, err)
		}
		wait()

		old, fresh := 0, 0
		for _, s := range buf.Peek(100, 1000) {
			for _, m := range s.Messages {
				if !slices.Contains(s.Channels, m.ChannelLogin) {
					t.Errorf("second for %v holds a message from %s", s.Channels, m.ChannelLogin)
				}
			}
			if slices.Equal(s.Channels, []string{"c"}) {
				fresh++
			} else {
				old++
			}
		}
		// About 5 full seconds each, and none while stopped.
		if old < 4 || old > 5 || fresh < 4 || fresh > 5 {
			t.Errorf("%d seconds of the first choice, %d of the second", old, fresh)
		}

		choose("a")
		current.fail <- errors.New("login expired")
		synctest.Wait()
		if got, _ := w.GetWatching(t.Context(), nil); len(got.Channels) != 0 || got.Problem != "login expired" {
			t.Errorf("after a failure: %v", got)
		}
		if got, err := choose("a"); err != nil || got.Problem != "" {
			t.Errorf("starting again: %v, %v", got, err)
		}
		w.Stop()
	})
}
