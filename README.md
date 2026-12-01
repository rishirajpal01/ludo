# Ludo

[![CI](https://github.com/rishirajpal01/ludo/actions/workflows/ci.yml/badge.svg)](https://github.com/rishirajpal01/ludo/actions/workflows/ci.yml)

A real-time multiplayer **Ludo** server written in Go, with a browser client
included. Two to four players are matched over WebSockets and play classic Ludo
on a server-authoritative engine.

- Pure, deterministic rules engine with table tests, a fuzz test and thousands of
  simulated games (`go test -race` clean)
- One goroutine per match, bounded queues everywhere, slow clients kicked instead of waited for
- Reconnect and resume, turn timers with auto-play, forfeits
- Graceful shutdown that lets running matches finish
- Config by flags or environment variables, Dockerfile, GitHub Actions CI
- Standard library only, except [`gorilla/websocket`](https://github.com/gorilla/websocket)
  (Go's standard library has no server-side WebSocket)

## Quick start

Requires Go 1.24 or newer.

```sh
go run ./cmd/server
```

The server opens **two browser tabs** for you (disable with `-open-browser=false`).
Each tab has a name pre-filled ("Player 1", "Player 2"); change it if you like,
press **Play** in both tabs, and the match starts. To play with a friend, share
the URL instead.

With Docker:

```sh
docker build -t ludo .
docker run --rm -p 8080:8080 ludo   # no tabs open in Docker; visit http://localhost:8080 yourself
```

## How to play

1. Enter a name, pick 2, 3 or 4 players and press **Play**. Wait for the table to fill.
2. Press **Roll dice** on your turn. Roll a **6** to bring a token out of the yard.
3. After rolling, your movable tokens glow. Click or tap one to move it.
4. Land on an opponent to **capture** it and send it back to its yard, unless it
   stands on a safe square (start squares and ★ stars).
5. A 6, a capture or reaching home gives you another roll. Three 6s in a row lose the turn.
6. Reach home with an **exact roll**. The first player with **all four tokens home** wins.

If you do nothing for 15 seconds the server plays for you; three missed turns in a
row forfeit. Refreshing the page resumes your match. Full details and the choices
made between Ludo variants are in [docs/rules.md](docs/rules.md).

## Configuration

Every setting is a flag or an environment variable. Flags win over the environment.

| Flag | Environment variable | Default | Meaning |
|---|---|---|---|
| `-addr` | `LUDO_ADDR` | `:8080` | Public HTTP and WebSocket address |
| `-admin` | `LUDO_ADMIN_ADDR` | `127.0.0.1:6060` | pprof and expvar address, empty disables |
| `-turn-timeout` | `LUDO_TURN_TIMEOUT` | `15s` | Time a player has to act |
| `-match-timeout` | `LUDO_MATCH_TIMEOUT` | `2h` | Safety cap on match length |
| `-drain-timeout` | `LUDO_DRAIN_TIMEOUT` | `10m` | Max time shutdown waits for matches |
| `-allowed-origins` | `LUDO_ALLOWED_ORIGINS` | empty | Extra browser origins (hosts) allowed to connect, `*` for any. Needed behind a proxy or custom domain |
| `-open-browser` | `LUDO_OPEN_BROWSER` | `true` (`false` in Docker) | Open two player tabs on start |
| `-log-level` | `LUDO_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `-need-six-to-leave` | `LUDO_NEED_SIX_TO_LEAVE` | `true` | Need a 6 to leave the yard |
| `-extra-turn-capture` | `LUDO_EXTRA_TURN_CAPTURE` | `true` | Capturing earns another roll |
| `-extra-turn-home` | `LUDO_EXTRA_TURN_HOME` | `true` | Reaching home earns another roll |
| `-max-missed-turns` | `LUDO_MAX_MISSED_TURNS` | `3` | Timeouts in a row before forfeit |

`PORT` is used as the listen port when `LUDO_ADDR` is not set.

Endpoints: `/` (client), `/ws` (game), `/healthz` (liveness), `/readyz` (readiness,
503 while draining).

## Protocol

JSON text frames over `ws://host/ws?player=<name>`. The `player` parameter is a
demo login: see [known limits](docs/architecture.md#known-limits-deliberately-out-of-scope).

Client to server:

```jsonc
{"type":"queue","mode":"2p"}                       // join a queue: 2p, 3p or 4p
{"type":"roll","room":"r_ab12…","v":0}             // v = state version you last saw
{"type":"move","room":"r_ab12…","v":1,"token":0}   // token 0-3
{"type":"cancel"}                                  // stop waiting in the queue
{"type":"resume","room":"r_ab12…"}                 // reattach after a reconnect
{"type":"leave","room":"r_ab12…"}                  // forfeit
```

Server to client:

```jsonc
{"type":"matched","room":"r_ab12…","seat":0}
{"type":"state","room":"r_ab12…","v":3,"phase":"awaiting_move","turn":0,
 "rolled":6,"legal":[0,1,2,3],"turnEndsAt":1767225600000,"winner":-1,"maxMissed":3,
 "players":[{"id":"alice","colour":0,"tokens":[-1,-1,-1,-1],"home":0,"online":true,"out":false,"missed":0}, …],
 "events":[{"kind":"rolled","player":0,"dice":6}]}
{"type":"error","code":"not_your_turn","v":3}
```

- `phase` is `awaiting_roll`, `awaiting_move` or `finished`. `winner` is a seat index, or -1.
- When finished, `reason` says why: `home` (all four tokens home), `forfeit` (everyone else left or timed out) or `time_limit`.
- A token is `-1` in the yard, `0`-`50` on the loop (relative to its colour's start),
  `51`-`56` in its home column and `57` at home.
- Every command must carry the current `v`. A stale `v` is rejected with
  `stale_version`, which makes double clicks and retries harmless.
- Event kinds: `rolled`, `moved`, `captured`, `turn_passed`, `turn_changed`, `player_out`, `won`.
- Error codes: `bad_json`, `unknown_type`, `queue_unavailable`, `no_such_room`,
  `not_in_room`, `name_taken`, `not_your_turn`, `wrong_phase`, `illegal_move`, `stale_version`,
  `finished`, `rate_limited`, `busy`.

Quick test from a terminal with [websocat](https://github.com/vi/websocat):

```sh
websocat "ws://localhost:8080/ws?player=alice"
{"type":"queue","mode":"2p"}
```

## Architecture

```
ws.Gateway  ->  match.Matchmaker  ->  room.Manager  ->  room.Room (one goroutine per match)
                                                          |-- game.Game (pure rules engine)
                                                          '-- store.Writer (async results)
```

The engine has no I/O, so it is trivially testable and deterministic. Each match
runs in a single goroutine that owns all of its state, which removes locking from
the hot path. See [docs/architecture.md](docs/architecture.md) for the design
decisions, shutdown sequence and known limits.

```
cmd/server        composition root and shutdown
internal/game     rules engine
internal/room     per-match actor
internal/match    matchmaker
internal/ws       WebSocket gateway
internal/proto    wire format
internal/store    async result persistence
internal/config   flags and environment
web               embedded browser client
```

## Development

```sh
go test -race ./...                                                  # everything
go test -run '^$' -fuzz FuzzInvariants -fuzztime 30s ./internal/game # fuzz the engine
go test -run '^$' -bench . -benchmem ./internal/game                 # ~125 ns and 2 allocs per command
node --test e2e/*.test.js                                            # browser end-to-end tests
```

The browser tests (`e2e/`) drive two real Chromium tabs against the real binary:
full game and win messages, leaving, idle forfeits, invalid moves, dropped
connections, refresh and duplicate names. They need Node 20+ and
[Playwright](https://playwright.dev) (`npm i -g playwright && npx playwright install chromium`).

CI runs formatting, `go vet`, the race-detector tests, a short fuzz run, a check
that the engine still compiles to WebAssembly, the browser tests and a Docker build.

## Hosting on your own domain

The game is a long-running process, so it does not run on Cloudflare Workers as-is.
[docs/cloudflare.md](docs/cloudflare.md) compares Cloudflare Containers, a Durable Objects
rewrite and Wasm, and recommends a path.

## Roadmap

Bot players to fill empty seats, real authentication (JWT), a Postgres result
store, Redis room leases for horizontal scaling, and Prometheus metrics.

## License

[MIT](LICENSE)
