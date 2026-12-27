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
	SizeCredit  float64 // how much a chat that is always fast amplifies the score
}

// DefaultConfig was tuned with cmd/replay -tune on 32 hours of recorded chat, against the moments
// viewers clipped.
func DefaultConfig() Config {
	return Config{
		Window:      5,
		Baseline:    180,
		Warmup:      60,
		Break:       60,
		Threshold:   3.5,
		Hold:        2,
		MinChatters: 12,
		Cooldown:    60,
		EmoteWeight: 0.5,
		SizeCredit:  0.25,
	}
}

// History is how many seconds a Store must remember for this config.
func (c Config) History() int { return max(c.Window+c.Baseline, c.Cooldown) }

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

// Engine scores any number of channels. All it knows is in the Store. Not safe for concurrent use.
type Engine struct {
	cfg      Config
	store    Store
	channels map[string]State
}

func NewEngine(cfg Config, store Store) *Engine {
	return &Engine{cfg: cfg, store: store, channels: map[string]State{}}
}

// Second is everything said in one complete second. Channels lists all that were being watched for
// the whole of it, because a silent channel and an unwatched one mean different things.
type Second struct {
	Unix     int64
	Channels []string
	Messages []chat.Message
}

// Score counts one second and returns a sample for each of its channels, skipping channels that
// already counted it. Seconds must arrive oldest first. On error nothing has changed, so the same
// second can be passed again.
func (e *Engine) Score(ctx context.Context, s Second) ([]Sample, error) {
	if err := e.load(ctx, s.Channels); err != nil {
		return nil, err
	}
	tallies := map[string]*Tally{}
	var names []string
	for _, name := range s.Channels {
		if tallies[name] == nil && s.Unix >= e.channels[name].Next {
			tallies[name] = &Tally{Users: map[string]struct{}{}}
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil, nil
	}
	slices.Sort(names)
	for _, m := range s.Messages {
		if t := tallies[m.ChannelLogin]; t != nil && !ignored(m) {
			t.add(m)
		}
	}

	now := s.Unix + 1
	states := make(map[string]State, len(names))
	queries := make([]Query, len(names))
	for i, name := range names {
		st := e.channels[name]
		if tallies[name].Messages > 0 {
			// Over a long silence "normal" goes stale, and ordinary chat would look like a burst.
			if st.First == 0 || s.Unix-st.Last > int64(e.cfg.Break) {
				st.First, st.Held, st.Fired = s.Unix, 0, false
			}
			st.Last = s.Unix
		}
		st.Next = now
		states[name] = st

		split := now - int64(e.cfg.Window)
		from := split
		if st.First > 0 {
			from = min(split, max(st.First, split-int64(e.cfg.Baseline)))
		}
		queries[i] = Query{Channel: name, From: from, Split: split, To: now}
	}

	if err := e.store.Write(ctx, s.Unix, tallies); err != nil {
		return nil, err
	}
	windows, err := e.store.Read(ctx, queries)
	if err != nil {
		return nil, err
	}
	out := make([]Sample, len(names))
	for i, name := range names {
		st := states[name]
		out[i] = e.sample(name, st, now, windows[i])
		e.cfg.Judge(&out[i], &st, now)
		states[name] = st
	}
	// Saving Next last is what makes a retry safe: until then, the second counts as not done.
	if err := e.store.SaveStates(ctx, states); err != nil {
		return nil, err
	}
	for name, st := range states {
		e.channels[name] = st
	}
	return out, nil
}

// load fetches what an earlier process saved about channels this one hasn't seen yet.
func (e *Engine) load(ctx context.Context, channels []string) error {
	var unseen []string
	for _, name := range channels {
		if _, ok := e.channels[name]; !ok {
			unseen = append(unseen, name)
		}
	}
	if len(unseen) == 0 {
		return nil
	}
	saved, err := e.store.LoadStates(ctx, unseen)
	if err != nil {
		return err
	}
	for _, name := range unseen {
		e.channels[name] = saved[name]
	}
	return nil
}

func (e *Engine) sample(channel string, st State, now int64, w Window) Sample {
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
	// A chat that is already fast can't multiply its speed the way a slow one can.
	size := math.Pow(max(1, s.Normal), e.cfg.SizeCredit)
	s.Score = z * (1 + e.cfg.EmoteWeight*lift) * min(1, breadth) * size
	return s
}

// Judge decides whether a scored sample is a spike, and updates st. It is separate from scoring so
// that tuning can try many rules on the same scores, replacing any earlier verdict.
func (c Config) Judge(s *Sample, st *State, now int64) {
	s.Spike = false
	if !s.Ready || s.Score < c.Threshold || s.Chatters < c.MinChatters {
		st.Held, st.Fired = 0, false
		return
	}
	st.Held++
	if st.Held >= c.Hold && !st.Fired && now-st.LastSpike >= int64(c.Cooldown) {
		s.Spike, st.Fired, st.LastSpike = true, true, now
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
