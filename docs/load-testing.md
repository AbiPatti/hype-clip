# Load testing

How much chat HypeClip can take, where it broke, and what fixed it. Measured on 2026-12-26.

**Result:** 1 million messages a minute for 5 minutes, with a p99 latency of 32.3 ms and no message lost, on one desktop PC with synthetic chat.

| Load, for 5 minutes | Messages lost | p50 | p95 | p99 | Slowest |
|---|---|---|---|---|---|
| 50,000 messages/min, 500 channels | 0 of 258,333 | 14.0 ms | 24.0 ms | **25.5 ms** | 32.7 ms |
| 1,000,000 messages/min, 100 channels | 0 of 5,166,651 | 18.8 ms | 30.8 ms | **32.3 ms** | 35.5 ms |

Each load was run three times. Every figure is the worst of the three, and none of the 18,000 deliveries took 50 ms or more.
Lost messages are per run, and the counts include 10 seconds of warmup.

![Grafana during a run at 1 million messages a minute: p99 steady below the 50 ms line, no failed calls, no dropped messages](images/load-test-grafana.png)

Grafana's p99 (about 39 ms) is an estimate from histogram buckets. The table uses the exact time of every delivery.

## What was measured

```
loadgen: synthetic chat --> ingest's buffer and sender --Twirp--> hype <--> Redis
                            |                                       |
                            +------------ measured time ------------+
```

The clock starts when a second of chat ends and stops when hype confirms that it is counted, scored and stored in Redis.

The rules were set before the first run:

- **The goal:** 50,000 messages a minute for 5 minutes, nothing lost, p99 under 50 ms.
- **Latency starts when a batch is due, not when it is sent.** If hype froze for two seconds, a tester that waits politely would record one slow call
  and miss all the others that were held up. This mistake is called coordinated omission.
- **Lost messages are counted in Redis.** The stored counts must equal the number sent, whatever the services report.
- **Ten simulated ingest processes** share the channels, so each run has 3,000 deliveries. One process sends one batch a second, and 300 are too few for a
  reliable p99. All ten send at the same moment, which is the worst case.
- **Three minutes of history are written first,** as if hype had joined a running stream. An empty history would be cheaper to process.

## Finding the limit

![p99 latency against the number of channels and the number of messages, before and after the fixes](images/load-test.svg)

The first version met the goal with 100 channels (36 ms) and missed it with 250 (52 ms), at the same number of messages. Channels were the
expensive part: with one ingest process, 1 channel took 8.5 ms and 500 took 82 ms.

After the fixes, p99 passes 50 ms somewhere between 1,000 and 2,000 channels, or between 1 and 2 million messages a minute. At 4 million it was slower
(96 ms), but still kept up and lost nothing. These steps ran for one minute each.

## What was slow

CPU profiles from Go's `pprof` showed two different problems. In a flame graph, a wider bar means more CPU time.

**Before,** at 500 channels: more than half of the time is `RedisStore.Read`.

![Flame graph before the fixes: RedisStore.Read covers about half of the width](images/flame-before.png)

**After,** under the same load: that bar is gone, and total CPU time fell from 1.88 to 0.57 seconds.

![Flame graph after the fixes: no single function dominates](images/flame-after.png)

Fixes were made one at a time, with the same test after each:

| p99 | 50k/min, 500 channels | 1M/min, 100 channels |
|---|---|---|
| Before | 77 ms | 102 ms |
| 1. Keep recent counts in hype | 33 ms | 83 ms |
| 2. Keep running word counts | not measured | 61 ms |
| 3. Write and read in one Redis round trip | 25 ms | 61 ms |
| 4. Count words in parallel | 26 ms | 34 ms |
| After (repeated for one minute) | **25 ms** | **33 ms** |

The first and last rows ran for one minute, the others for 30 seconds.

1. **Every second, hype read back three minutes of counts it had written itself.** It now keeps a copy and only asks Redis for what it did not write, such as after a
   restart. This is safe because each channel has a single writer. The cost is about 4 KB of memory per channel.
2. **The words shown on the dashboard were recounted from the last 5 seconds of chat, every second.** Counts are now adjusted as messages arrive and expire.
3. **Writing counts and reading chatters were separate round trips.** They now share one. This helped with many channels and made no difference with many messages.
4. **Batches wait for each other, and word counting was most of that wait.** Channels are independent, so it is now spread over the processor's cores, and messages are decoded
   before the wait begins.

**The results did not change.** Before and after, scoring 33.8 hours of recorded chat finds the same 278 moments. Replaying it through Redis went from 28.9 to 17.7 seconds.

## What this does not show

- **It is not real chat.** Message texts are sampled from recordings, but they arrive evenly and every channel is equally busy. Real chat comes in bursts, and a few channels
  dominate. The largest channels recorded so far average about 8 messages a second, and 14 in their busiest minute. This test sent 167 a second to each.
- **It is a million messages, not a million requests.** Chat is sent in one batch per second, so hype handled 10 calls a second.
- **Everything shared one PC,** so there is no network between the services. On separate machines, every round trip would add its delay.
- **Twitch is not included.** Receiving a message from Twitch was benchmarked separately: decoding takes about 6 microseconds.
  The limits of a real Twitch connection were not tested.
- **It is not the time until a clip exists.** That also depends on Twitch and on the two seconds a moment must last.
- **The first second after a restart is slower,** roughly 200 ms with 2,000 channels, while hype reads its history back. Warmup leaves it out.
- **Five minutes is not a day.** Longer runs were not tested.

**Hardware:** Ryzen 7 7800X3D (8 cores), 32 GB of memory, Windows 11, Redis 8 in Docker Desktop.

## Run it yourself

```
docker compose -f deploy/loadtest/compose.yaml up -d
go run ./cmd/loadgen -rate 50000 -channels 100 -for 5m
```

The first command starts a separate Redis, Prometheus and Grafana. The images take about 1.6 GB of disk. `loadgen` starts its own hype service without a clipper, so it
cannot touch the live system or make clips. It exits with an error code if the goal is missed.

- **Prometheus** collects numbers: every two seconds it reads the `/metrics` page of each program and stores the values.
- **Grafana** draws them. The dashboard is at http://localhost:3001 during a run.

| Option | Meaning |
|---|---|
| `-rate 50000` | Messages a minute, over all channels |
| `-channels 100` | Channels sharing those messages |
| `-ingests 10` | Simulated ingest processes |
| `-for 1m` | How long to measure |
| `-warmup 10s` | Load before measuring starts |
| `-csv file` | Save the time of every delivery |
| `-profile file` | Save a CPU profile of hype. Open it with `go tool pprof -http=: file` |
| `-redis address` | Another Redis for the test. The live one is refused |

Message texts come from recordings in `data/`, or from a few built-in lines if there are none.

To remove everything, including the downloaded images:

```
docker compose -f deploy/loadtest/compose.yaml down
docker rmi prom/prometheus:v3.17.0 grafana/grafana:13.4.1-slim
```

The live services publish the same numbers at `/metrics` (hype on port 8090, ingest on 8092). `hype -pprof` turns on profiling.
