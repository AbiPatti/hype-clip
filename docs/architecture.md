# Architecture

HypeClip watches Twitch chat, detects sudden bursts of activity and clips the moment that caused them.

**Status:** live chat ingestion, recording and Redis-backed hype scoring work today. Clipping and the dashboard are in progress.

```
Twitch EventSub (WebSocket) ──► internal/twitch/eventsub ──► internal/live ──┬──► cmd/watch   (terminal)
Twitch Helix (REST) ◄── lookups, subscriptions ──────────────────┘           ├──► cmd/record  (JSON Lines)
                                                                             └──► cmd/ingest ──Twirp──► cmd/hype ◄──► Redis
                                                                                                        (scores, spikes)
```

## Ingestion
- One WebSocket carries chat for every watched channel.
- A connection silent for longer than its keepalive window plus 5 seconds is replaced, with exponential
  backoff from 1 to 30 seconds.
- When Twitch moves a session to another server, the old socket is read until the new one is ready, and for
  2 seconds after. Overlapping deliveries are removed by message ID.
- Messages sent while fully disconnected are lost: EventSub does not replay them.

## Delivery to the hype service
`cmd/ingest` and `cmd/hype` are separate processes. The contract is `proto/hype.proto`, served with Twirp.

- Chat is grouped into whole seconds and sent once per second. Scoring only uses finished seconds, so this adds no delay to it.
- Each second lists the channels watched for all of it, so a silent channel and an unwatched one are never confused.
- A call succeeds only once the second is stored in Redis. Until then ingest keeps it and retries, in order.
- ingest holds up to 6 minutes of chat (or 300,000 messages) and then drops the oldest, since scoring looks back about 5 minutes.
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
Once per second, each channel's last 5 seconds are compared with its own previous 5 minutes:

```
z     = (rate now - mean baseline rate) / max(standard deviation, Poisson floor)
score = z × (1 + 0.5 × rise in emote share) × (unique chatters / messages)
```

- The baseline is measured in 5-second blocks, so like is compared with like.
- Emotes amplify a burst but can't create one. Unique chatters discount spam from a few people.
- The Poisson floor keeps very quiet or very even chats from producing huge scores.
- A spike needs a score of 5 for 2 consecutive seconds from at least 8 people, at most once a minute per channel.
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
- Every watched second is written, including silent ones. A missing second means nobody was counting, and it is left
  out of the baseline instead of being read as silence.
- A second only counts as done once its state is saved. A restarted process continues with identical scores.
- After an unwatched gap of up to a minute, scoring resumes once it has 5 fully watched seconds. After longer it warms up again.
- Every key expires and nothing is persisted to disk: the data is only useful for minutes.
- Known gap: a Twitch connection that dies silently is noticed after about 15 seconds, which are read as silence.

## Tuning
The score settings are starting values that have not been tuned against labeled moments yet.
