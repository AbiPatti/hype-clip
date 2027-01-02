// Package bus announces what services are doing over Redis pub/sub. Announcements are for whoever is
// listening right now: nothing is stored, so a listener that was away must ask for the current state.
package bus

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/redis/go-redis/v9"
	"google.golang.org/protobuf/proto"

	"github.com/AbiPatti/hype-clip/rpc/clipperpb"
	"github.com/AbiPatti/hype-clip/rpc/hypepb"
)

const (
	readingsTopic = "hypeclip:readings"
	clipsTopic    = "hypeclip:clips"

	timeout = 800 * time.Millisecond
	// Enough for hype catching up on everything ingest can hold.
	queueSize = 512

	retryAfter = 200 * time.Millisecond
	quietFor   = 3 * time.Second
)

// quiet stops the Redis library printing over our output. Its errors are returned to us anyway.
type quiet struct{}

func (quiet) Printf(context.Context, string, ...any) {}

// Connect returns a client that connects when first used, and again whenever the connection is lost.
func Connect(addr string) *redis.Client {
	redis.SetLogger(quiet{})
	return redis.NewClient(&redis.Options{
		Addr:                  addr,
		DialTimeout:           timeout,
		ReadTimeout:           timeout,
		ContextTimeoutEnabled: true,
	})
}

type message struct {
	topic string
	body  []byte
}

// Publisher announces in the background and drops what it can't deliver, so the work being announced
// never waits for Redis.
type Publisher struct {
	rdb   *redis.Client
	queue chan message
}

// NewPublisher announces until ctx ends.
func NewPublisher(ctx context.Context, rdb *redis.Client) *Publisher {
	p := &Publisher{rdb: rdb, queue: make(chan message, queueSize)}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case m := <-p.queue:
				p.rdb.Publish(ctx, m.topic, m.body)
			}
		}
	}()
	return p
}

func (p *Publisher) Readings(r *hypepb.Readings) { p.send(readingsTopic, r) }
func (p *Publisher) Clip(c *clipperpb.Clip)      { p.send(clipsTopic, c) }

func (p *Publisher) send(topic string, m proto.Message) {
	body, err := proto.Marshal(m)
	if err != nil {
		return // only possible for text that isn't valid UTF-8, which Twitch doesn't send
	}
	select {
	case p.queue <- message{topic, body}:
	default:
	}
}

// Listener receives announcements, one call at a time.
type Listener struct {
	Readings func(*hypepb.Readings)
	Clip     func(*clipperpb.Clip)
	// Joined is called each time listening starts, including after a lost connection. Anything
	// announced before it was missed.
	Joined func()
}

// Listen runs until ctx ends, reconnecting as needed.
func (l Listener) Listen(ctx context.Context, rdb *redis.Client) {
	for {
		l.listen(ctx, rdb)
		select {
		case <-ctx.Done():
			return
		case <-time.After(retryAfter):
		}
	}
}

// listen returns at the first sign of trouble. The library would reconnect by itself, but if Redis then
// refused the subscription it would stay connected and never hear anything again.
func (l Listener) listen(ctx context.Context, rdb *redis.Client) {
	topics := []string{readingsTopic, clipsTopic}
	sub := rdb.Subscribe(ctx, topics...)
	defer sub.Close()
	// Ending ctx doesn't interrupt a read that is waiting, closing does.
	defer context.AfterFunc(ctx, func() { sub.Close() })()

	asked := false
	for {
		event, err := sub.ReceiveTimeout(ctx, quietFor)
		var failure net.Error
		if errors.As(err, &failure) && failure.Timeout() && !asked {
			// Nothing to announce, or a connection that died without a word. A ping tells which.
			if sub.Ping(ctx) != nil {
				return
			}
			asked = true
			continue
		}
		if err != nil {
			return
		}
		asked = false
		switch e := event.(type) {
		case *redis.Subscription:
			if e.Kind == "subscribe" && e.Count == len(topics) {
				l.Joined()
			}
		case *redis.Message:
			l.receive(e)
		}
	}
}

func (l Listener) receive(m *redis.Message) {
	switch m.Channel {
	case readingsTopic:
		r := &hypepb.Readings{}
		if proto.Unmarshal([]byte(m.Payload), r) == nil {
			l.Readings(r)
		}
	case clipsTopic:
		c := &clipperpb.Clip{}
		if proto.Unmarshal([]byte(m.Payload), c) == nil {
			l.Clip(c)
		}
	}
}
