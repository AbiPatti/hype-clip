# Setup

Run every command from the project folder.

## Twitch application

Twitch only gives chat to registered applications. Registering is free.

1. Turn on two-factor authentication for your Twitch account. Twitch requires it.
2. Open the [Twitch developer console](https://dev.twitch.tv/console/apps) and select **Register Your Application**.
3. Choose any unused name. Set the OAuth redirect URL to `http://localhost:3000/callback`, and the client type to **Confidential**.
4. Open the application with **Manage**, copy the client ID, and create a client secret.
5. Copy `.env.example` to `.env` and fill in both values:

   ```
   TWITCH_CLIENT_ID=your client ID
   TWITCH_CLIENT_SECRET=your client secret
   ```

6. Log in:

   ```
   go run ./cmd/auth
   ```

HypeClip asks for permission to read chat and to create clips. The login is saved in `.hypeclip/token.json` and renews itself.
Keep that file and `.env` private. Git ignores both.

## Starting the system

```
go run ./cmd/up
```

This starts Redis through Docker if it is not running, builds the services into `bin/`, and runs them together. If one of them
fails, the others are stopped and the reason is printed. The dashboard page has to be built first (see the
[README](../README.md#quick-start)).

| Option | Meaning |
|---|---|
| `-clips` | Make real, public clips. Without it, clips are only simulated. |
| `-channels a,b` | Start listening to these channels right away. |

Ctrl+C stops the services but leaves Redis running. To stop Redis too:

```
docker compose -f deploy/compose.yaml down
```

## Running services separately

This is useful for restarting one service while the others keep running. Use one terminal for each of the last four commands:

```
docker compose -f deploy/compose.yaml up -d
go run ./cmd/hype
go run ./cmd/clipper -dry-run
go run ./cmd/ingest
go run ./cmd/api
```

Here the clipper makes real clips unless it is given `-dry-run`.

| Option | Meaning |
|---|---|
| `hype -threshold 6` | Score that counts as a moment. The default is 3.5, and higher is stricter. |
| `hype -memory` | Keep the scoring state in memory instead of Redis. The live dashboard will not receive scores. |
| `clipper -max-per-hour 10` | Most clips to make in an hour, across all channels. The default is 30. |
| `hype -pprof` | Serve CPU and memory profiles at `/debug/pprof/`. |
| `ingest -channels a,b` | Start with these channels instead of waiting for the dashboard. |

## Recording and replaying chat

```
go run ./cmd/record -channels xqc,shroud -for 1h
```

Recordings go to `data/<channel>/<date>.jsonl`. They contain usernames, so treat them as private. Recording stops when all
recordings together reach 5 GB, which `-max-gb` changes. Dates in file names are in UTC, so an evening recording in the Americas
can carry the next day's date.

```
go run ./cmd/api -replay 2026-12-24 -from 17:35
```

`-replay` takes the date in the file name. `-from` is a local time. Without it, replay starts six minutes into the recording, so
there is enough history to score against.

To grade the scoring against viewers' clips, save those clips first. This needs the Twitch login and takes a minute or two. Do it within a
week of recording, because Twitch deletes past broadcasts and clips can't be placed in time without them.

```
go run ./cmd/replay -fetch
go run ./cmd/replay
```

| Option | Meaning |
|---|---|
| `replay -threshold 5` | Grade a different threshold. |
| `replay -list` | List every pick and every missed highlight, with links. |
| `replay -tune` | Try thousands of settings and show the best. |
| `replay -channels a,b` | Only these channels. |
| `replay -redis` | Count in Redis instead of in memory. Uses its own Redis database (14). |

## Settings

Settings are read from `.env` or from environment variables.

| Setting | Default | Meaning |
|---|---|---|
| `TWITCH_CLIENT_ID`, `TWITCH_CLIENT_SECRET` | none | Credentials of the Twitch application |
| `TWITCH_REDIRECT_URI` | `http://localhost:3000/callback` | Must match the URL registered with Twitch |
| `HYPECLIP_TOKEN_PATH` | `.hypeclip/token.json` | Where the login is saved |
| `HYPECLIP_DATA_DIR` | `data` | Recordings and clip records |
| `REDIS_ADDR` | `127.0.0.1:6379` | Redis address |
| `HYPE_ADDR`, `HYPE_URL` | port 8090 | Where hype listens, and how ingest reaches it |
| `CLIPPER_ADDR`, `CLIPPER_URL` | port 8091 | Where the clipper listens, and how hype and api reach it |
| `INGEST_ADDR`, `INGEST_URL` | port 8092 | Where ingest listens, and how api reaches it |
| `API_ADDR` | `127.0.0.1:8080` | Where the dashboard is served |
| `KINESIS_STREAM` | empty | Stream that finished clips are sent to for permanent storage. Empty keeps them on this PC only |
| `AWS_REGION` | none | AWS region of that stream. Required when it is set |

The services have no authentication between them. Keep them on localhost or a private network.

## Common problems

| Problem | Fix |
|---|---|
| "already running" when starting | Another copy is open. Stop it with Ctrl+C in its terminal. |
| Docker could not start Redis | Open Docker Desktop, wait until it is ready, and try again. |
| "the page isn't built yet" | Run the two `npm` commands from the README. |
| Twitch says the redirect URL does not match | It must be identical in the Twitch console and in `.env`. |
| Twitch login expired | Run `go run ./cmd/auth` again. |
| A channel stays silent | Check that it is live and that people are chatting. |
| Clips do not play in the page | Open it as `localhost`, not `127.0.0.1`. Twitch's player checks the name. |
| The page does not move | Your system asks for reduced motion. Select **Turn on motion** in the page. |

## Changing the service contracts

The contracts are the `.proto` files in `proto/`. After editing one, regenerate `rpc/` (Windows only for now):

```
powershell -ExecutionPolicy Bypass -File proto/generate.ps1
```
