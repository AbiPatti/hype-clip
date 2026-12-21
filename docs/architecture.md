# Architecture

HypeClip watches Twitch chat, detects sudden bursts of activity and clips the moment that caused them.

**Status:** live chat ingestion and recording work today. Scoring, clipping and the dashboard are in progress.

```
Twitch EventSub (WebSocket) ──► internal/twitch/eventsub ──► internal/live ──┬──► cmd/watch   (terminal)
Twitch Helix (REST) ◄── lookups, subscriptions ──────────────────┘           └──► cmd/record  (JSON Lines)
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
