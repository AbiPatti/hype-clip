# Architecture

HypeClip watches Twitch chat, detects sudden bursts of activity and clips the moment that caused them.

**Status:** live chat ingestion, recording and Redis-backed hype scoring work today. Clipping and the dashboard are in progress.

```
Twitch EventSub (WebSocket) ──► internal/twitch/eventsub ──► internal/live ──┬──► cmd/watch   (terminal)
Twitch Helix (REST) ◄── lookups, subscriptions ──────────────────┘           ├──► cmd/record  (JSON Lines)
                                                                             └──► cmd/hype    (scores, spikes) ◄──► Redis
```

## Ingestion
- One WebSocket carries chat for every watched channel.
- A connection silent for longer than its keepalive window plus 5 seconds is replaced, with exponential
  backoff from 1 to 30 seconds.
- When Twitch moves a session to another server, the old socket is read until the new one is ready, and for
  2 seconds after. Overlapping deliveries are removed by message ID.
- Messages sent while fully disconnected are lost: EventSub does not replay them.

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
| `hype:{channel}:state` | hash | first and last message, last spike |

- Messages are totalled in the process and written once per second in a pipeline. Writes are absolute totals, so
  a retry after a timeout can't count a message twice. This requires a single writer per channel.
- Every watched second is written, including silent ones. A missing second means nobody was counting, and it is left
  out of the baseline instead of being read as silence.
- After downtime of up to a minute, scoring resumes once it has 5 fully watched seconds. After longer it warms up again.
- If Redis is unreachable, scoring pauses while counting continues in memory, and the backlog is written on recovery.
- Every key expires and nothing is persisted to disk: the data is only useful for minutes.
- Known gap: a Twitch disconnect shorter than a minute, with the process still running, is read as silence.

## Tuning
The score settings are starting values that have not been tuned against labeled moments yet.
