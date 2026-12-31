# Architecture

HypeClip watches Twitch chat, detects sudden bursts of activity and clips the moment that caused them.

**Status:** live chat ingestion, recording, Redis-backed hype scoring, automatic clipping and the live dashboard work today.

```
Twitch EventSub (WebSocket) ──► internal/twitch/eventsub ──► internal/live ──┬──► cmd/watch   (terminal)
Twitch Helix (REST) ◄── lookups, subscriptions ──────────────────┘           ├──► cmd/record  (JSON Lines)
                                                                             └──► cmd/ingest ──Twirp──► cmd/hype ◄──► Redis
                                                                                                        (scores, spikes)
                                                                                                              │ Twirp
Twitch Helix (REST) ◄── create clip, check it exists ────────────────────────────────────────────────── cmd/clipper ──► data/clips.jsonl

cmd/hype ─────┐
              ├──► Redis pub/sub ──► cmd/api ──SSE──► web/ (React)
cmd/clipper ──┘
```

## Ingestion
- One WebSocket carries chat for every watched channel.
- A connection silent for longer than its keepalive window plus 5 seconds is replaced, with exponential
  backoff from 1 to 30 seconds.
- When Twitch moves a session to another server, the old socket is read until the new one is ready, and for
  2 seconds after. Overlapping deliveries are removed by message ID.
- Messages sent while fully disconnected are lost: EventSub does not replay them.

### Choosing channels
ingest serves `proto/ingest.proto` on localhost. The dashboard's channel picker calls the api, which passes the choice on.

- `SetChannels` replaces the whole list, so repeating a request is harmless. An empty list stops listening.
- Names are checked with Twitch and emotes loaded before the current stream is touched. A mistyped name changes nothing.
- A change ends the connection and opens a new one, so a second or two of chat is missed on channels that stay. Those seconds
  are marked unwatched, not silent.
- If Twitch rejects the login, listening stops and the page shows why.
- The choice is not saved by ingest. The browser remembers the last one and offers it again.

## Delivery to the hype service
`cmd/ingest` and `cmd/hype` are separate processes. The contract is `proto/hype.proto`, served with Twirp.

- Chat is grouped into whole seconds and sent once per second. Scoring only uses finished seconds, so this adds no delay to it.
- Each second lists the channels watched for all of it, so a silent channel and an unwatched one are never confused.
- A call succeeds only once the second is stored in Redis. Until then ingest keeps it and retries, in order.
- ingest holds up to 6 minutes of chat (or 300,000 messages, about 150 MB) and then drops the oldest, more than the 3 minutes scoring looks back.
- Delivery is at least once. The next second to count is saved per channel, so a repeated second is skipped, even after a restart.
- The buffer is in memory: chat is lost while ingest itself is down.
- There is no authentication between the services, so hype listens on localhost only.

After changing the contract, regenerate the code with `powershell -ExecutionPolicy Bypass -File proto/generate.ps1`.

## Recording
- Chat is stored as `<data dir>/<channel>/<UTC date>.jsonl`, one message per line.
- `cmd/record` never drops queued messages; `cmd/watch` may, since it is display only.
- Buffers are flushed every 2 seconds, which bounds what a process crash can lose.
- Total recording size is capped (5 GB by default) and the cap includes earlier runs.
- Recorded hours count only gaps of 5 minutes or less between messages, so downtime isn't reported as coverage.

## Hype score
Once per second, each channel's last 5 seconds are compared with its own previous 3 minutes:

```
z     = (rate now - mean baseline rate) / max(standard deviation, Poisson floor)
score = z × (1 + 0.5 × rise in emote share) × (unique chatters / messages) × max(1, mean baseline rate)^0.25
```

- The baseline is measured in 5-second blocks, so like is compared with like.
- Emotes amplify a burst but can't create one. Unique chatters discount spam from a few people.
- The last factor gives credit for size. A chat that is always fast can't multiply its speed the way a slow one can, so without it the
  biggest channels almost never spike.
- The Poisson floor keeps very quiet or very even chats from producing huge scores.
- A spike needs a score of 3.5 for 2 consecutive seconds from at least 12 people, at most once a minute per channel.
- Bots and `!commands` are ignored. 7TV, BetterTTV and FrankerFaceZ emotes are matched by name.

## Scoring state
Live scoring keeps its state in Redis, so a restarted process resumes with its baseline and cooldowns.

| Key | Type | Contents |
|---|---|---|
| `hype:{channel}:counts:<minute>` | hash | messages and emotes per second |
| `hype:{channel}:chatters:<second>` | HyperLogLog | unique chatters |
| `hype:{channel}:state` | hash | first and last message, next second to count, hold and cooldown state |

- Counts are written as totals, not increments, so redoing a second after a failure can't count a message twice. This
  requires a single writer per channel.
- hype keeps its own copy of the counts it wrote and asks Redis only for the rest, such as after a restart. If Redis loses its data while hype keeps
  running, only the unique chatters of the last 5 seconds are lost, so scores are too low for a few seconds. Unique chatters are always counted in Redis.
- Every watched second is written, including silent ones. A missing second means nobody was counting, and it is left
  out of the baseline instead of being read as silence.
- A second only counts as done once its state is saved. A restarted process continues with identical scores.
- After an unwatched gap of up to a minute, scoring resumes once it has 5 fully watched seconds. After longer it warms up again.
- Every key expires and nothing is persisted to disk: the data is only useful for minutes.
- Known gap: a Twitch connection that dies silently is noticed after about 15 seconds, which are read as silence.

## Clipping
`cmd/hype` sends each spike to `cmd/clipper` in the background, so a slow or absent clipper never delays scoring. The
contract is `proto/clipper.proto`. Twitch cuts and stores the video; HypeClip keeps a record of each moment.

- Twitch only clips the live present: a clip ends about 5 seconds after the request and lasts at most 60 seconds. A normal clip
  asks for 30 seconds. A late one asks for more, so it still reaches back to before the spike. After 40 seconds the
  moment is recorded as missed.
- The clipper writes a moment down before accepting it and continues unfinished ones after a restart.
- A moment is identified by channel and spike time, so a repeated delivery never makes a second clip.
- Creating a clip only starts it. The clipper polls until the clip can be looked up, for up to 60 seconds.
- Timeouts and server errors are retried with backoff while the moment can still be captured. Rate limits wait for the reset time
  Twitch gives. Other refusals (offline, clips restricted) are final.
- Twitch has no idempotency key, so retrying after a timeout can create two clips. That is preferred over losing the moment.
  Afterwards the clipper searches for clips its account made in that period: a copy is noted, and a clip whose reply was lost is adopted.
- Spikes within 30 seconds of another clip are skipped, and `-max-per-hour` (30) limits clips across all channels.
- Every step is timestamped, from the chat message to the clip being viewable.
- Known gap: a spike is lost if hype stops before handing it to the clipper, since hype holds it in memory.

Records are appended to `<data dir>/clips.jsonl`, one JSON object per change; the last line for an ID is its current state.

## Permanent history (optional)
With `KINESIS_STREAM` set, every ready clip is also sent to AWS: Kinesis, then the Lambda function in `lambda/persist`, then DynamoDB.
[`deploy/aws/template.yaml`](../deploy/aws/template.yaml) describes all of it. **Status:** tested against a local stand-in for AWS, not deployed yet.

- Sending happens in the background and never delays a clip. While AWS is unreachable, clips wait and are retried, at most a minute apart.
- Sent clips are noted in `<data dir>/clips-sent.txt`. After a restart the rest is sent. Deleting that file sends the whole history again, for example to a new table.
- Delivery is at least once. The table key is the channel, then the spike time and clip ID, so a repeated clip overwrites itself.
- The function tries every record in a batch and reports the ones that failed. Kinesis delivers again from the first of those.
- A record that can never be saved moves to an SQS queue, so it can't block the ones behind it. Other failures are retried for 23 hours, just short of
  the 24 that Kinesis keeps data. After that, a note about the records goes to the same queue.
- The function's role can only read this stream, write to this table and queue, and write its own log.
- Practice mode sends nothing. The dashboard still reads its clips from the clipper, not from DynamoDB.

## Dashboard
`cmd/api` is the only service the browser talks to. It serves the built page, answers questions over Twirp
(`proto/dashboard.proto`) and pushes live events over Server-Sent Events at `/events`.

- hype announces every scored second and the clipper every change to a clip, on the Redis pub/sub topics `hypeclip:readings` and
  `hypeclip:clips`. Announcing happens in the background and is dropped if Redis is down, so it never delays scoring or clipping.
- Pub/sub stores nothing, so events are only a fast path. The page reads the current state each time it connects, after it has
  started listening, and the api tells open pages to read it again whenever it rejoins Redis or the clipper comes back.
- A clip's state only moves forward in the page, so a list read just before a live event can't undo it.
- A browser that falls 512 events behind is disconnected. It reconnects and catches up from the current state.
- The api checks ingest, hype, Redis and the clipper every 2 seconds, and the page shows which parts are running.
- The api keeps the last 5 minutes of readings per channel in memory. After a restart the chart refills from live data.
- The page and the api share one origin, so there is no CORS configuration, and other websites can't change channels through a visitor's browser.
- There is no login. Anyone who can reach the api can change channels, so it listens on localhost only.
- Usernames never leave the hype service. The page only shows words and emotes that at least two messages had in common.
- Animations follow the system's reduced-motion setting, with a button to turn them on.

`cmd/api -replay <day>` runs recorded chat through the same scoring and clipping code at its original pace, inside one process. Twitch
isn't asked for clips, and the page labels those moments as practice runs.

## Running it
`cmd/up` builds the services and runs them as separate processes. If one stops, it stops the rest and says which one failed,
so the system is never left half running. It starts the clipper in practice mode unless given `-clips`.

## Measuring
hype and ingest publish counters and timings for Prometheus at `/metrics`: delivery time, time per batch, Redis round trips, failed calls and dropped messages.
`hype -pprof` also serves CPU and memory profiles. Both are on localhost only, like the services.

`cmd/loadgen` tests the path from ingest's buffer to Redis with synthetic chat. [load-testing.md](load-testing.md) has the results and the limits:
1 million messages a minute with a p99 of 32.3 ms, on one PC.

## Tuning
`cmd/replay` scores recorded chat at full speed with the live engine and grades the picks against clips that viewers made.

**What counts as right.** Twitch lists the clips of a channel and where in the broadcast they are. Clips showing mostly the same video form one
moment, and the 10 moments per hour that most people clipped are the highlights. Accounts that clipped three or more of the recorded channels
are left out, since that is a clipping service and not a viewer. A pick is right if at least half of its video is also in a viewer's clip.

**What is optimized.** F2, which combines precision and recall and counts recall double: a missed moment is gone, a dull clip can be deleted.
No channel may get more than 15 clips an hour, because clipping nonstop would otherwise win.

**Result** (2026-12-26, 33.8 hours, 11 channels, 23,760 settings tried):

| | Highlights caught (recall) | Picks that were highlights (precision) | F2 |
|---|---|---|---|
| Tuned settings, on the data they were tuned on | 60% | 30% | 0.50 |
| **HypeClip, each channel graded with settings tuned on the others** | **51%** | **29%** | **0.44** |
| "Chat is N times faster than normal", tuned and graded the same way | 54% | 24% | 0.43 |
| Random picks, same number per channel | 19% | 11% | 0.17 |

- The simple rule comes close: it catches slightly more, and more of its clips are dull. The scoring formula itself adds less than tuning does.
- Precision is a lower bound. A good moment nobody clipped counts as wrong, which is common on small channels.
- Eleven channels from two days is a small sample. The formula was also chosen on this data, so channels recorded later are the real test.
- Twitch documents a clip's `vod_offset` as its start. Clips of different lengths only line up with their creation times if it is the end.
- Following the page cursor of Get Clips repeats some clips and skips others, so clips are requested in short time ranges, several times.

A full replay takes about 0.5 seconds in memory and 18 seconds through Redis (Ryzen 7 7800X3D, Redis in Docker). Both find the same
moments except for one, because Redis counts unique chatters approximately.

