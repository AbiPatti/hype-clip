# HypeClip
### Abinash Patti

[![CI](https://github.com/AbiPatti/hype-clip/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/AbiPatti/hype-clip/actions/workflows/ci.yml)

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
                            +- Redis --+--> Kinesis --> Lambda --> DynamoDB   (optional, AWS)
                                 |
                                api --> dashboard
```

| Service | Job |
|---|---|
| `ingest` | Holds one WebSocket to Twitch and sends chat on in whole seconds |
| `hype` | Scores every channel once a second against its own recent normal |
| `clipper` | Asks Twitch for a clip and follows it until it can be watched |
| `api` | Serves the dashboard and pushes live updates to it |

The services are written in Go and call each other with Twirp. Redis holds the scoring state and carries live events. The
dashboard is React and TypeScript.

Any service can restart on its own. While `hype` or Redis is down, `ingest` holds up to six minutes of chat and
delivers it afterwards, and each message is counted once. [docs/architecture.md](docs/architecture.md) covers the design,
the failure handling and the known gaps.

## How a moment is detected

Once a second, every channel gets a score:

```
score = z-score of chat speed × emote boost × crowd share × size credit
```

| Part | Meaning |
|---|---|
| z-score | How far the last 5 seconds are above the channel's previous 3 minutes, relative to how much its chat usually varies |
| Emote boost | Up to 1.5x when people use more emotes than usual |
| Crowd share | Different people divided by messages, so one spammer can't fake a crowd |
| Size credit | A boost for chats that are always fast, since they can't multiply their speed the way a slow one can |

A score of 3.5 for two seconds in a row, from at least 12 people, makes a clip. These values were
[tuned on what viewers clipped](#tuned-on-what-viewers-clipped).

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

Use the date of your own recording. This needs neither Redis nor a Twitch login, and never makes clips.

### Tuned on what viewers clipped

`cmd/replay` runs every recording through the scorer at full speed and grades the result against the moments viewers clipped themselves.

```
go run ./cmd/replay -fetch   # save the viewers' clips, once after recording
go run ./cmd/replay          # replay and grade the current settings
go run ./cmd/replay -tune    # search for better settings
```

On 33.8 hours of recorded chat from 11 channels, one full replay takes about half a second. Graded only on channels the settings were
not tuned on, HypeClip catches 51% of the most-clipped moments. Random picks, using as many clips, catch 19%.
[docs/architecture.md](docs/architecture.md#tuning) explains how this is measured and where it falls short.

## Load tested

| Synthetic chat, 5 minutes, one PC | p99 latency | Messages lost |
|---|---|---|
| 50,000 messages a minute, 500 channels | 25.5 ms | 0 |
| 1,000,000 messages a minute, 100 channels | 32.3 ms | 0 |

Latency runs from the end of a second of chat until `hype` confirms it is scored and stored in Redis. Each figure is the worst of three runs.

![p99 latency against load, before and after the fixes](docs/images/load-test.svg)

The first version missed the 50 ms goal at 250 channels. Profiling showed that `hype` read three minutes of its own history back from Redis every second.
Fixing that and three smaller problems cut p99 from 77 to 25 ms at 500 channels. [docs/load-testing.md](docs/load-testing.md) has the method, the
profiles, every fix, and what the test does not show.

## Clip history on AWS

Finished clips can also be saved permanently, with the reason each one was made. They go through Kinesis and a Go Lambda function into DynamoDB, all defined in
[one template](deploy/aws/template.yaml).

![DynamoDB table with one row per clip: channel, time, chatters, score, top word](docs/images/aws/dynamodb.png)

[docs/aws.md](docs/aws.md) walks through it with screenshots: deploying, a clip passing through, what happens when a part fails, and what it costs.

## Development

```
go vet ./...
go test ./...
npm --prefix web test
```

Every push and pull request is checked by GitHub Actions: tests with the race detector and a real Redis, lint, the dashboard build, and a scan of the whole
history for secrets. Deploying to AWS is one button that runs the same checks first and uses no stored key. [docs/ci.md](docs/ci.md) explains both.

[docs/setup.md](docs/setup.md) also covers running services separately, all settings and common problems.

## Status

Ingestion, scoring, clipping and the dashboard all work, on one machine. The scoring settings are tuned on recorded
chat, and the pipeline is load tested. Clip history on AWS works and is optional. Next is measuring the delay from a live moment to the dashboard.
