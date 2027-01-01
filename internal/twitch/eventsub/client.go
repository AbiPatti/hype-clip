// Package eventsub receives Twitch EventSub notifications over a WebSocket and keeps the
// connection alive across keepalive timeouts, Twitch-initiated reconnects and network drops.
package eventsub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/coder/websocket"

	"github.com/AbiPatti/hype-clip/internal/chat"
)

const DefaultURL = "wss://eventsub.wss.twitch.tv/ws"

const (
	// Twitch sends session_welcome right after connecting, and closes sessions that
	// don't subscribe to anything within 10 seconds.
	welcomeTimeout = 10 * time.Second
	// Extra slack on top of the keepalive window before we give up on a silent connection.
	keepaliveGrace = 5 * time.Second
	// How long the old socket stays open after a handoff, to collect events already on their way.
	handoffDrain = 2 * time.Second
	maxBackoff   = 30 * time.Second
	dedupSize    = 4096
)

type Client struct {
	// URL overrides DefaultURL, e.g. to point at the Twitch CLI's mock server.
	URL string
	// Subscribe is called once per new session and must create its subscriptions promptly.
	// Not called after a Twitch-initiated reconnect, since subscriptions carry over.
	Subscribe func(ctx context.Context, sessionID string) error
	// OnChat runs on the read loop: a slow handler backs up the socket, so hand work off.
	OnChat func(chat.Message)
	// OnConnection, if set, reports when chat starts and stops flowing, on the same goroutine as OnChat.
	// A handoff between servers isn't a stop.
	OnConnection func(up bool)
	Logger       *slog.Logger

	grace time.Duration // overrides keepaliveGrace in tests
}

// event is one read from a socket. During a handoff two sockets feed the same loop.
type event struct {
	conn *websocket.Conn
	env  *envelope
	err  error
}

type dialResult struct {
	conn *websocket.Conn
	sess *session
	err  error
}

// Run connects and keeps receiving until ctx is cancelled or Subscribe returns a Permanent error.
func (c *Client) Run(ctx context.Context) error {
	log := c.logger()
	backoff := time.Second
	for {
		started := time.Now()
		err := c.runSession(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var perm *permanentError
		if errors.As(err, &perm) {
			return perm.err
		}
		// A session that stayed up for a while was healthy; start the backoff over.
		if time.Since(started) > time.Minute {
			backoff = time.Second
		}
		log.Warn("eventsub disconnected, retrying", "err", err, "in", backoff)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func (c *Client) runSession(ctx context.Context) error {
	log := c.logger()
	// Cancelling on return also closes every socket this session opened.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	current, sess, err := c.dial(ctx, c.url())
	if err != nil {
		return err
	}
	if err := c.Subscribe(ctx, sess.ID); err != nil {
		_ = current.CloseNow()
		return fmt.Errorf("subscribe: %w", err)
	}
	log.Info("eventsub connected", "session", sess.ID, "keepalive", sess.keepalive())

	if c.OnConnection != nil {
		c.OnConnection(true)
		defer c.OnConnection(false)
	}

	events := make(chan event)
	go c.pump(ctx, current, sess, events)

	// EventSub delivers at least once, so the same notification can arrive twice,
	// especially around reconnects. The dedup window outlives the reconnect handoff.
	seen := newDedup(dedupSize)
	var handoff chan dialResult // non-nil while connecting to a replacement server

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()

		case r := <-handoff:
			if r.err != nil {
				return fmt.Errorf("reconnect: %w", r.err)
			}
			old := current
			current, handoff = r.conn, nil
			go c.pump(ctx, current, r.sess, events)
			time.AfterFunc(handoffDrain, func() { old.Close(websocket.StatusNormalClosure, "reconnected") })
			log.Info("eventsub reconnected", "session", r.sess.ID)

		case ev := <-events:
			if ev.err != nil {
				// Losing the old socket is expected during a handoff; the new one takes over.
				if ev.conn != current || handoff != nil {
					continue
				}
				return ev.err
			}
			switch ev.env.Metadata.MessageType {
			case "notification":
				if seen.add(ev.env.Metadata.MessageID) {
					c.handleNotification(ev.env)
				}
			case "session_reconnect":
				if ev.conn != current || handoff != nil {
					continue
				}
				if ev.env.Payload.Session == nil {
					return errors.New("session_reconnect without session")
				}
				// Dial in the background: Twitch keeps sending on the old socket until the
				// new one is welcomed, so it has to be read the whole time.
				handoff = make(chan dialResult)
				go c.dialHandoff(ctx, ev.env.Payload.Session.ReconnectURL, handoff)
			case "revocation":
				if s := ev.env.Payload.Subscription; s != nil {
					log.Warn("eventsub subscription revoked", "type", s.Type, "status", s.Status)
				}
			}
		}
	}
}

// pump forwards everything read from conn until it fails or the session ends.
func (c *Client) pump(ctx context.Context, conn *websocket.Conn, sess *session, out chan<- event) {
	defer func() { _ = conn.CloseNow() }()
	grace := c.grace
	if grace == 0 {
		grace = keepaliveGrace
	}
	for {
		env, err := readEnvelope(ctx, conn, sess.keepalive()+grace)
		select {
		case out <- event{conn: conn, env: env, err: err}:
		case <-ctx.Done():
			return
		}
		if err != nil {
			return
		}
	}
}

func (c *Client) dialHandoff(ctx context.Context, url string, out chan<- dialResult) {
	conn, sess, err := c.dial(ctx, url)
	select {
	case out <- dialResult{conn: conn, sess: sess, err: err}:
	case <-ctx.Done():
		if conn != nil {
			_ = conn.CloseNow()
		}
	}
}

func (c *Client) dial(ctx context.Context, url string) (*websocket.Conn, *session, error) {
	dialCtx, cancel := context.WithTimeout(ctx, welcomeTimeout)
	defer cancel()
	conn, _, err := websocket.Dial(dialCtx, url, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("dial: %w", err)
	}
	conn.SetReadLimit(1 << 20)

	env, err := readEnvelope(ctx, conn, welcomeTimeout)
	if err != nil {
		_ = conn.CloseNow()
		return nil, nil, fmt.Errorf("waiting for welcome: %w", err)
	}
	if env.Metadata.MessageType != "session_welcome" || env.Payload.Session == nil {
		_ = conn.CloseNow()
		return nil, nil, fmt.Errorf("expected session_welcome, got %q", env.Metadata.MessageType)
	}
	return conn, env.Payload.Session, nil
}

// readEnvelope reads one message. If nothing arrives within timeout the read is cancelled,
// which also closes the connection: the right outcome, since Twitch has gone silent.
func readEnvelope(ctx context.Context, conn *websocket.Conn, timeout time.Duration) (*envelope, error) {
	readCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_, data, err := conn.Read(readCtx)
	if err != nil {
		return nil, err
	}
	var env envelope
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, fmt.Errorf("decode message: %w", err)
	}
	return &env, nil
}

func (c *Client) handleNotification(env *envelope) {
	if env.Metadata.SubscriptionType != "channel.chat.message" || c.OnChat == nil {
		return
	}
	var ev chatEvent
	if err := json.Unmarshal(env.Payload.Event, &ev); err != nil {
		c.logger().Warn("bad chat event", "err", err)
		return
	}
	c.OnChat(ev.toMessage(env.Metadata.MessageTimestamp, time.Now()))
}

func (c *Client) url() string {
	if c.URL != "" {
		return c.URL
	}
	return DefaultURL
}

func (c *Client) logger() *slog.Logger {
	if c.Logger != nil {
		return c.Logger
	}
	return slog.Default()
}

type permanentError struct{ err error }

func (e *permanentError) Error() string { return e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

// Permanent marks a Subscribe error that retrying won't fix (bad channel, missing scope),
// so Run stops instead of reconnecting forever.
func Permanent(err error) error { return &permanentError{err: err} }

// dedup is a fixed-size set of recently seen message IDs; the oldest ID is evicted first.
type dedup struct {
	set  map[string]struct{}
	ring []string
	next int
}

func newDedup(size int) *dedup {
	return &dedup{set: make(map[string]struct{}, size), ring: make([]string, size)}
}

// add reports whether id is new.
func (d *dedup) add(id string) bool {
	if _, ok := d.set[id]; ok {
		return false
	}
	if old := d.ring[d.next]; old != "" {
		delete(d.set, old)
	}
	d.ring[d.next] = id
	d.set[id] = struct{}{}
	d.next = (d.next + 1) % len(d.ring)
	return true
}
