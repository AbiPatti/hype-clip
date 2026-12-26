# HypeClip
### Abinash Patti

HypeClip listens to live Twitch chat, notices when a crowd suddenly reacts, and clips the moment automatically.

![The HypeClip dashboard: a live chart of chat activity, caught moments, and a diagram of the running services](docs/images/dashboard.png)

Each channel is compared with its own recent history. A quiet chat waking up counts as much as a busy one exploding, and
one person spamming does not count as a crowd.

After the [one-time setup](#quick-start), one command starts everything:

```
go run ./cmd/up
```

Then open http://localhost:8080 and choose the channels to listen to.

## How it works

```
Twitch chat --> ingest --> hype --> clipper --> Twitch clips
                            |          |
                            +- Redis --+
                                 |
                                api --> dashboard
```

| Service | Job |
|---|---|
| `ingest` | Holds one WebSocket to Twitch and sends chat on in whole seconds |
| `hype` | Scores every channel once a second against its previous five minutes |
| `clipper` | Asks Twitch for a clip and follows it until it can be watched |
| `api` | Serves the dashboard and pushes live updates to it |

The services are written in Go and call each other with Twirp. Redis holds the scoring state and carries live events. The
dashboard is React and TypeScript.

Any service can restart on its own. While `hype` or Redis is down, `ingest` holds up to six minutes of chat and
delivers it afterwards, and each message is counted once. [docs/architecture.md](docs/architecture.md) covers the design,
the failure handling and the known gaps.

## Quick start

You need [Go](https://go.dev/dl/) 1.27 or newer, [Node.js](https://nodejs.org/) 24 or newer,
[Docker](https://www.docker.com/products/docker-desktop/) and a Twitch account.

1. Create a Twitch application and put its credentials in `.env`. [docs/setup.md](docs/setup.md) shows how.

2. Log in. This opens Twitch in the browser.

   ```
   go run ./cmd/auth
   ```

3. Build the dashboard.

   ```
   npm --prefix web install
   npm --prefix web run build
   ```

4. Start everything.

   ```
   go run ./cmd/up
   ```

5. Open http://localhost:8080, add a few channels that are live, and select **Start listening**.

Scores appear after about a minute, once HypeClip has learned what is normal for each chat. Press Ctrl+C to stop.

This runs in practice mode: moments are detected, but no clips are made. To make real ones:

```
go run ./cmd/up -clips
```

Real clips are public and belong to the Twitch account that is logged in.

## Record and replay

Chat can be recorded and played back through the same scoring and dashboard later:

```
go run ./cmd/record -channels xqc,shroud -for 1h
go run ./cmd/record -stats
go run ./cmd/api -replay 2026-12-24
```

Use the date of your own recording. Replay needs neither Redis nor a Twitch login, and never makes clips.

## Development

```
go vet ./...
go test ./...
npm --prefix web test
```

[docs/setup.md](docs/setup.md) also covers running services separately, all settings and common problems.

## Status

Ingestion, scoring, clipping and the dashboard work today, on one machine. The scoring settings are sensible starting values
that have not been tuned yet. Next are tuning against labeled moments, load testing, and permanent clip history on AWS.
