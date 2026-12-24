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

// History is how many seconds a Store must remember for this config.
func (c Config) History() int { return max(c.Window+c.Baseline, c.Cooldown) }

// After a longer pause between ticks (a sleeping laptop, say) the seconds in between weren't watched.
const maxStall = 5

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
	State
	watched int64 // seconds before this are committed; 0 until this process sees a message
	held    int
	fired   bool // already reported the burst in progress
}

func NewEngine(cfg Config, store Store) *Engine {
	return &Engine{cfg: cfg, store: store, channels: map[string]*channelState{}}
}

// Restore picks up what an earlier process saved, and returns the channels whose baseline is still
// recent enough to use. Call it before the first Observe.
func (e *Engine) Restore(ctx context.Context, channels []string, now time.Time) ([]string, error) {
	states, err := e.store.LoadStates(ctx, channels)
	if err != nil {
		return nil, err
	}
	var resumed []string
	for _, name := range channels {
		st, ok := states[name]
		if !ok {
			continue
		}
		// Kept even when the baseline is too old, because the cooldown may still apply.
		e.channels[name] = &channelState{State: st}
		if now.Unix()-st.Last <= int64(e.cfg.Break) {
			resumed = append(resumed, name)
		}
	}
	return resumed, nil
}

// Observe counts one message.
func (e *Engine) Observe(m chat.Message) {
	if ignored(m) {
		return
	}
	sec := m.ReceivedAt.Unix()
	st := e.channels[m.ChannelLogin]
	if st == nil {
		st = &channelState{State: State{First: sec, Last: sec}, watched: sec}
		e.channels[m.ChannelLogin] = st
	}
	if st.watched == 0 {
		// Restored: this second began before we were listening, so its count would be too low.
		st.watched = sec + 1
	}
	// After an outage the missing seconds look like silence, and normal chat would look like a burst.
	if sec-st.Last > int64(e.cfg.Break) {
		st.First, st.held, st.fired = sec, 0, false
	}
	st.Last = max(st.Last, sec)
	e.store.Add(m.ChannelLogin, sec, m.UserID, len(m.Emotes) > 0)
}

// Tick scores every channel on the full seconds before now. Call it once per second. If the store
// fails, counting continues and the next Tick catches up. Samples returned with an error are valid.
func (e *Engine) Tick(ctx context.Context, now time.Time) ([]Sample, error) {
	names := make([]string, 0, len(e.channels))
	for name := range e.channels {
		names = append(names, name)
	}
	slices.Sort(names)

	sec := now.Unix()
	var spans []Span
	queries := make([]Query, len(names))
	for i, name := range names {
		st := e.channels[name]
		if st.watched > 0 && st.watched < sec {
			from := st.watched
			if sec-from > maxStall {
				from = sec - 1
			}
			spans = append(spans, Span{name, from, sec})
			st.watched = sec
		}
		split := sec - int64(e.cfg.Window)
		from := min(split, max(st.First, split-int64(e.cfg.Baseline)))
		queries[i] = Query{Span{name, from, sec}, split}
	}

	err := e.store.Commit(ctx, spans)
	var windows []Window
	if err == nil {
		windows, err = e.store.Read(ctx, queries)
	}
	if err != nil {
		for _, st := range e.channels {
			st.held = 0 // the threshold must be held for consecutive seconds, and this one is unknown
		}
		return nil, err
	}

	out := make([]Sample, len(names))
	states := make(map[string]State, len(names))
	for i, name := range names {
		st := e.channels[name]
		out[i] = e.sample(name, st, sec, windows[i])
		e.applyRules(&out[i], st, sec)
		states[name] = st.State
	}
	return out, e.store.SaveStates(ctx, states)
}

func (e *Engine) sample(channel string, st *channelState, now int64, w Window) Sample {
	s := Sample{Channel: channel, At: time.Unix(now, 0), Chatters: w.Chatters}
	split := len(w.Buckets) - e.cfg.Window
	recent := w.Buckets[split:]
	// Unwatched seconds are left out. Counting them as zero would lower "normal" and make ordinary
	// chat look like a burst.
	past := make([]Bucket, 0, split)
	for _, b := range w.Buckets[:split] {
		if b.Known {
			past = append(past, b)
		}
	}

	msgs, emotes := sum(recent)
	s.Rate = float64(msgs) / float64(e.cfg.Window)
	s.EmoteShare = share(emotes, msgs)
	pastMsgs, pastEmotes := sum(past)
	if len(past) > 0 {
		s.Normal = float64(pastMsgs) / float64(len(past))
	}

	watched := !slices.ContainsFunc(recent, func(b Bucket) bool { return !b.Known })
	s.Ready = watched && len(past) >= e.cfg.Warmup && now-st.Last <= int64(e.cfg.Break)
	if !s.Ready || msgs == 0 {
		return s
	}

	mean, dev := blockStats(past, e.cfg.Window)
	z := max(0, (s.Rate-mean)/dev)
	// Emotes amplify a burst but can't create one.
	lift := max(0, s.EmoteShare-share(pastEmotes, pastMsgs))
	// One person sending 20 messages is spam; 20 people sending one each is hype.
	breadth := float64(s.Chatters) / float64(msgs)
	s.Score = z * (1 + e.cfg.EmoteWeight*lift) * min(1, breadth)
	return s
}

func (e *Engine) applyRules(s *Sample, st *channelState, now int64) {
	if !s.Ready || s.Score < e.cfg.Threshold || s.Chatters < e.cfg.MinChatters {
		st.held, st.fired = 0, false
		return
	}
	st.held++
	if st.held >= e.cfg.Hold && !st.fired && now-st.LastSpike >= int64(e.cfg.Cooldown) {
		s.Spike, st.fired, st.LastSpike = true, true, now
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
