// Package score decides when a channel's chat is reacting to something. It compares the last few
// seconds with that channel's own recent normal, so one threshold works for any size of chat.
package score

import (
	"context"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/AbiPatti/hype-clip/internal/chat"
)

// Config durations are whole seconds.
type Config struct {
	Window      int     // the "now" being judged
	Baseline    int     // the "normal" before it
	Warmup      int     // baseline needed before a channel can spike
	Break       int     // silence after which the old baseline is thrown away
	Threshold   float64 // score needed to count as hype
	Hold        int     // consecutive seconds above Threshold
	MinChatters int     // distinct people needed in Window
	Cooldown    int     // between spikes on one channel
	EmoteWeight float64 // how much a rise in emote use amplifies the score
}

// DefaultConfig is a reasoned starting point, not yet tuned against labeled moments.
func DefaultConfig() Config {
	return Config{
		Window:      5,
		Baseline:    300,
		Warmup:      60,
		Break:       60,
		Threshold:   5,
		Hold:        2,
		MinChatters: 8,
		Cooldown:    60,
		EmoteWeight: 0.5,
	}
}

// History is how many seconds of counters a Store must keep for this config.
func (c Config) History() int { return c.Window + c.Baseline }

// Sample is one channel's state at one second.
type Sample struct {
	Channel    string
	At         time.Time
	Ready      bool    // false while there's too little history to judge
	Rate       float64 // messages per second now
	Normal     float64 // messages per second in the baseline
	EmoteShare float64 // share of current messages containing an emote
	Chatters   int
	Score      float64
	Spike      bool // true only on the second a spike is declared
}

// Engine scores any number of channels. Not safe for concurrent use.
type Engine struct {
	cfg      Config
	store    Store
	channels map[string]*channelState
}

type channelState struct {
	first, last int64 // seconds of the first and latest message since the last break
	held        int
	fired       bool // already reported the burst in progress
	lastSpike   int64
}

func NewEngine(cfg Config, store Store) *Engine {
	return &Engine{cfg: cfg, store: store, channels: map[string]*channelState{}}
}

// Observe counts one message.
func (e *Engine) Observe(ctx context.Context, m chat.Message) error {
	if ignored(m) {
		return nil
	}
	sec := m.ReceivedAt.Unix()
	st := e.channels[m.ChannelLogin]
	if st == nil {
		st = &channelState{first: sec, last: sec}
		e.channels[m.ChannelLogin] = st
	}
	// After an outage the missing seconds look like silence, and normal chat would look like a burst.
	if sec-st.last > int64(e.cfg.Break) {
		st.first, st.held, st.fired = sec, 0, false
	}
	st.last = max(st.last, sec)
	return e.store.Add(ctx, m.ChannelLogin, sec, m.UserID, len(m.Emotes) > 0)
}

// Tick scores every channel on the full seconds before now. Call it once per second.
func (e *Engine) Tick(ctx context.Context, now time.Time) ([]Sample, error) {
	names := make([]string, 0, len(e.channels))
	for name := range e.channels {
		names = append(names, name)
	}
	slices.Sort(names)

	out := make([]Sample, 0, len(names))
	for _, name := range names {
		s, err := e.sample(ctx, name, now.Unix())
		if err != nil {
			return nil, err
		}
		e.applyRules(&s, e.channels[name], now.Unix())
		out = append(out, s)
	}
	return out, nil
}

func (e *Engine) sample(ctx context.Context, channel string, now int64) (Sample, error) {
	st, window := e.channels[channel], int64(e.cfg.Window)
	s := Sample{Channel: channel, At: time.Unix(now, 0)}
	split := now - window
	from := max(st.first, split-int64(e.cfg.Baseline))
	if split < from {
		from = split
	}

	buckets, err := e.store.Buckets(ctx, channel, from, now)
	if err != nil {
		return s, err
	}
	past, recent := buckets[:split-from], buckets[split-from:]

	msgs, emotes := sum(recent)
	s.Rate = float64(msgs) / float64(window)
	s.EmoteShare = share(emotes, msgs)
	pastMsgs, pastEmotes := sum(past)
	if len(past) > 0 {
		s.Normal = float64(pastMsgs) / float64(len(past))
	}
	if s.Chatters, err = e.store.Chatters(ctx, channel, split, now); err != nil {
		return s, err
	}

	s.Ready = len(past) >= e.cfg.Warmup && now-st.last <= int64(e.cfg.Break)
	if !s.Ready || msgs == 0 {
		return s, nil
	}

	mean, dev := blockStats(past, e.cfg.Window)
	z := max(0, (s.Rate-mean)/dev)
	// Emotes amplify a burst but can't create one.
	lift := max(0, s.EmoteShare-share(pastEmotes, pastMsgs))
	// One person sending 20 messages is spam; 20 people sending one each is hype.
	breadth := float64(s.Chatters) / float64(msgs)
	s.Score = z * (1 + e.cfg.EmoteWeight*lift) * min(1, breadth)
	return s, nil
}

func (e *Engine) applyRules(s *Sample, st *channelState, now int64) {
	if !s.Ready || s.Score < e.cfg.Threshold || s.Chatters < e.cfg.MinChatters {
		st.held, st.fired = 0, false
		return
	}
	st.held++
	if st.held >= e.cfg.Hold && !st.fired && now-st.lastSpike >= int64(e.cfg.Cooldown) {
		s.Spike, st.fired, st.lastSpike = true, true, now
	}
}

// blockStats returns the mean and standard deviation of the message rate over window-sized blocks.
// Single seconds are much noisier than a window's average, so comparing against them would hide bursts.
func blockStats(b []Bucket, window int) (mean, dev float64) {
	var rates []float64
	for end := len(b); end >= window; end -= window {
		msgs, _ := sum(b[end-window : end])
		rates = append(rates, float64(msgs)/float64(window))
	}
	if len(rates) == 0 {
		return 0, 1
	}
	for _, r := range rates {
		mean += r
	}
	mean /= float64(len(rates))
	for _, r := range rates {
		dev += (r - mean) * (r - mean)
	}
	dev = math.Sqrt(dev / float64(len(rates)))
	// Messages arriving at random vary by at least this much (Poisson). Without the floor, a very
	// even or nearly silent baseline would turn a handful of messages into a huge score.
	floor := math.Sqrt(max(mean, 1/float64(window)) / float64(window))
	return mean, max(dev, floor)
}

func sum(b []Bucket) (msgs, emotes int) {
	for _, x := range b {
		msgs += x.Messages
		emotes += x.Emotes
	}
	return msgs, emotes
}

func share(part, whole int) float64 {
	if whole == 0 {
		return 0
	}
	return float64(part) / float64(whole)
}

var bots = map[string]bool{
	"nightbot": true, "streamelements": true, "streamlabs": true, "fossabot": true,
	"moobot": true, "wizebot": true, "botrixoficial": true, "sery_bot": true,
}

// ignored drops bots and commands: a giveaway makes hundreds of people type !join at once,
// which looks exactly like hype.
func ignored(m chat.Message) bool {
	return bots[m.UserLogin] || strings.HasPrefix(m.Text, "!")
}
