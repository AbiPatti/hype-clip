// Package loadtest sends synthetic chat through the real ingest code into a running hype service, and
// checks what came out the other end.
package loadtest

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/AbiPatti/hype-clip/internal/chat"
	"github.com/AbiPatti/hype-clip/internal/ingest"
	"github.com/AbiPatti/hype-clip/internal/score"
	"github.com/AbiPatti/hype-clip/rpc/hypepb"
)

const (
	tick  = 20 * time.Millisecond
	crowd = 5000 // people in each channel
	// How long a backlog may take to clear after the load stops.
	drainWait = 30 * time.Second
	// Counts expire about 5 minutes after they are written, so long runs are checked along the way.
	checkEvery = 60
	checkAfter = 5 // seconds a count may still be on its way
)

type Config struct {
	HypeURL  string
	Rate     int // messages per minute, over all channels
	Channels int
	Ingests  int // simulated ingest processes, which share out the channels
	Warmup   time.Duration
	For      time.Duration
	Samples  []chat.Message // where message text and emotes come from
	Log      *slog.Logger
}

// Second is the delivery of one second of chat by one ingest.
type Second struct {
	Unix    int64
	Ingest  int
	Latency time.Duration // from the end of the second until hype confirmed it
	Call    time.Duration // the successful call alone
}

type Result struct {
	Sent, Stored int // over warmup and measurement together
	Undelivered  int // seconds still waiting in ingest at the end, or dropped by it
	FailedCalls  int
	Expected     int      // deliveries there should have been while measuring
	Seconds      []Second // measured deliveries only, oldest first
	Measured     time.Duration
	Rate         float64 // messages per minute confirmed while measuring
	RedisBytes   int64   // memory in use when the load ended
}

// Lost is how many messages were sent but not stored. Negative means some were counted twice.
func (r Result) Lost() int { return r.Sent - r.Stored }

// Run blocks until the load has been sent and checked.
func Run(ctx context.Context, cfg Config, rdb *redis.Client) (Result, error) {
	cfg.Ingests = min(cfg.Ingests, cfg.Channels)
	store := score.NewRedisStore(rdb, score.DefaultConfig().History())
	// A new name for every run, so earlier runs can't be mistaken for this one. Twitch names can't
	// contain a dash, so these can never be real channels.
	run := time.Now().Unix()
	channels := make([]string, cfg.Channels)
	for i := range channels {
		channels[i] = fmt.Sprintf("load-%d-%d", run, i)
	}

	// Leaves time to write the history before chat starts.
	start := time.Now().Unix() + 5
	if err := writeHistory(ctx, store, channels, start, cfg.Rate); err != nil {
		return Result{}, err
	}
	if time.Now().Unix() >= start {
		return Result{}, fmt.Errorf("writing history for %d channels took too long", cfg.Channels)
	}
	// Otherwise the next run would share Redis with these for five minutes.
	defer cleanUp(rdb, channels[0])
	measureFrom := start + int64(cfg.Warmup.Seconds())
	end := measureFrom + int64(cfg.For.Seconds())

	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	buffers := make([]*ingest.Buffer, cfg.Ingests)
	recorders := make([]*recorder, cfg.Ingests)
	var senders sync.WaitGroup
	defer senders.Wait()
	defer stop()
	for i := range buffers {
		var mine []string
		for c := i; c < len(channels); c += cfg.Ingests {
			mine = append(mine, channels[c])
		}
		buffers[i] = ingest.NewBuffer(mine, time.Now())
		buffers[i].SetConnected(true, time.Unix(start-1, 0))
		recorders[i] = &recorder{ingest: i, next: hypepb.NewHypeServiceProtobufClient(cfg.HypeURL,
			&http.Client{Transport: &http.Transport{}})}
		s := &ingest.Sender{Buffer: buffers[i], Hype: recorders[i], Log: cfg.Log}
		senders.Go(func() { s.Run(runCtx) })
	}

	// The checks run beside the load, because the oldest counts expire during a long run.
	check := &checker{store: store, channels: channels, next: start}
	checked := make(chan error, 1)
	go func() { checked <- check.follow(runCtx, end) }()

	sent, err := generate(ctx, cfg, channels, buffers, start, end)
	if err != nil {
		return Result{}, err
	}
	res := Result{Sent: sent, Measured: cfg.For, Expected: cfg.Ingests * int(cfg.For.Seconds())}
	// Messages that arrive just as a second closes are filed under the next, so one more is checked.
	res.Undelivered = drain(ctx, buffers, recorders, end+1)
	if err := <-checked; err != nil {
		return res, err
	}
	if err := check.through(ctx, end+1); err != nil {
		return res, err
	}
	res.Stored = check.stored
	info := rdb.InfoMap(ctx, "memory").Val() // zero if unavailable; it's only for the report
	res.RedisBytes, _ = strconv.ParseInt(info["Memory"]["used_memory"], 10, 64)

	delivered := 0
	for _, r := range recorders {
		r.mu.Lock()
		res.FailedCalls += r.failed
		for _, s := range r.seconds {
			if s.Unix >= measureFrom && s.Unix < end {
				res.Seconds = append(res.Seconds, s.Second)
				// A backlog delivered after the load stopped is not sustained throughput.
				if s.done.Unix() <= end {
					delivered += s.messages
				}
			}
		}
		r.mu.Unlock()
	}
	slices.SortFunc(res.Seconds, func(a, b Second) int {
		if a.Unix != b.Unix {
			return int(a.Unix - b.Unix)
		}
		return a.Ingest - b.Ingest
	})
	res.Rate = float64(delivered) / cfg.For.Minutes()
	return res, ctx.Err()
}

// writeHistory gives every channel a full baseline, as if hype had been restarted in the middle of a
// stream. Reading an empty baseline is cheaper, so without this the results would flatter.
func writeHistory(ctx context.Context, store *score.RedisStore, channels []string, start int64, rate int) error {
	seconds := int64(score.DefaultConfig().History())
	mean := float64(rate) / 60 / float64(len(channels))
	for sec := start - seconds; sec < start; sec++ {
		tallies := make(map[string]*score.Tally, len(channels))
		for _, c := range channels {
			n := int(mean + rand.Float64())
			tallies[c] = &score.Tally{Messages: n, Emotes: n / 3}
		}
		if err := store.Write(ctx, sec, tallies); err != nil {
			return err
		}
	}
	states := make(map[string]score.State, len(channels))
	for _, c := range channels {
		states[c] = score.State{First: start - seconds, Last: start - 1, Next: start}
	}
	return store.SaveStates(ctx, states)
}

// generate adds messages at a fixed rate whether or not anything downstream keeps up.
func generate(ctx context.Context, cfg Config, channels []string, buffers []*ingest.Buffer, start, end int64) (sent int, err error) {
	begin := time.Unix(start, 0)
	total := int(int64(cfg.Rate) * (end - start) / 60)
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-time.After(time.Until(begin)):
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	for sent < total {
		now := time.Now()
		// Timers and the wall clock drift apart, so the wait above can end a moment early. ingest would
		// rightly ignore a message from before the first full second.
		if now.Before(begin) {
			now = begin
		}
		// The last messages must still belong to the last second.
		if last := time.Unix(end, 0).Add(-time.Millisecond); now.After(last) {
			now = last
		}
		due := min(total, int(float64(cfg.Rate)/60*now.Sub(begin).Seconds())+1)
		for ; sent < due; sent++ {
			m := cfg.Samples[rand.IntN(len(cfg.Samples))]
			c := sent % len(channels)
			user := strconv.Itoa(rand.IntN(crowd))
			m.ID = strconv.FormatInt(start, 36) + "-" + strconv.Itoa(sent)
			m.ChannelID, m.ChannelLogin = strconv.Itoa(c), channels[c]
			m.UserID, m.UserLogin, m.UserName = "1000"+user, "viewer_"+user, "Viewer_"+user
			m.SentAt, m.ReceivedAt = now, now
			buffers[c%len(buffers)].Add(m)
		}
		if now.Unix() >= end-1 && now.Nanosecond() >= int(999*time.Millisecond) {
			break
		}
		select {
		case <-ctx.Done():
			return sent, ctx.Err()
		case <-t.C:
		}
	}
	return sent, nil
}

// cleanUp removes the keys of one run. Those it misses expire by themselves.
func cleanUp(rdb *redis.Client, channel string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	run := strings.TrimSuffix(channel, "-0")
	var keys []string
	for key := range rdb.Scan(ctx, 0, "hype:{"+run+"-*", 5000).Iterator().Vals(ctx) {
		if keys = append(keys, key); len(keys) == 5000 {
			rdb.Unlink(ctx, keys...)
			keys = nil
		}
	}
	if len(keys) > 0 {
		rdb.Unlink(ctx, keys...)
	}
}

// drain waits for everything up to end to be delivered and returns how many seconds were not.
func drain(ctx context.Context, buffers []*ingest.Buffer, recorders []*recorder, end int64) int {
	deadline := time.Now().Add(drainWait)
	for {
		missing := 0
		for i := range buffers {
			missing += int(max(0, end-1-recorders[i].through.Load()))
		}
		if missing == 0 || time.Now().After(deadline) || ctx.Err() != nil {
			return missing
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// recorder notes when hype confirms each second.
type recorder struct {
	hypepb.HypeService
	next    hypepb.HypeService
	ingest  int
	through atomic.Int64 // latest second confirmed

	mu      sync.Mutex
	failed  int
	seconds []confirmed
}

type confirmed struct {
	Second
	done     time.Time
	messages int
}

func (r *recorder) IngestBatch(ctx context.Context, req *hypepb.IngestBatchRequest) (*hypepb.IngestBatchResponse, error) {
	began := time.Now()
	resp, err := r.next.IngestBatch(ctx, req)
	done := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		r.failed++
		return nil, err
	}
	for _, s := range req.Seconds {
		r.seconds = append(r.seconds, confirmed{Second{Unix: s.Unix, Ingest: r.ingest,
			Latency: done.Sub(time.Unix(s.Unix+1, 0)), Call: done.Sub(began)}, done, len(s.Messages)})
		r.through.Store(s.Unix)
	}
	return resp, nil
}

// checker adds up what Redis says was counted, independently of what any service reported.
type checker struct {
	store    *score.RedisStore
	channels []string
	next     int64
	stored   int
}

func (c *checker) follow(ctx context.Context, end int64) error {
	for c.next+checkEvery+checkAfter+60 < end {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Until(time.Unix(c.next+checkEvery+checkAfter+60, 0))):
		}
		if err := c.through(ctx, c.next+checkEvery); err != nil {
			return err
		}
	}
	return nil
}

func (c *checker) through(ctx context.Context, to int64) error {
	for part := range slices.Chunk(c.channels, 50) {
		queries := make([]score.Query, len(part))
		for i, name := range part {
			queries[i] = score.Query{Channel: name, From: c.next, Split: to - 1, To: to}
		}
		windows, err := c.store.Read(ctx, queries)
		if err != nil {
			return fmt.Errorf("check what was stored: %w", err)
		}
		for _, w := range windows {
			for _, b := range w.Buckets {
				c.stored += b.Messages
			}
		}
	}
	c.next = to
	return nil
}

// Percentile returns the smallest value that at least p percent of the values do not exceed.
func Percentile(values []time.Duration, p float64) time.Duration {
	if len(values) == 0 {
		return 0
	}
	s := slices.Sorted(slices.Values(values))
	i := int(float64(len(s))*p/100+0.9999999) - 1
	return s[min(max(i, 0), len(s)-1)]
}
