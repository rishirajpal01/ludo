# Hosting on Cloudflare

Goal: serve this game on your own domain through Cloudflare. This page compares
the realistic options and recommends one. **Nothing here is built yet**; the
code only has the portability groundwork listed at the end.

## ELI5

Cloudflare Workers are tiny functions that wake up per request. Ludo needs
something that stays awake: a match is a long conversation between two or more
browsers, and the server keeps the board in memory. So we either (a) give Ludo
a real always-on box that Cloudflare fronts, or (b) rewrite the game so each
match lives inside a special Cloudflare object built for exactly this.

## What the game needs from a host

- Long-lived WebSocket connections (a match lasts minutes).
- One place that owns each match's state and its turn timer. Today that is one
  goroutine per match inside one process.
- A timer per match (turn timeout, forfeits) that fires even when nobody sends anything.

## Options

### A. Cloudflare Containers running the existing Go image (recommended first step)

A small Worker on your domain receives the request and forwards it, including
the WebSocket upgrade, to a container running the image from the
[Dockerfile](../Dockerfile). The Go code does not change.

- Fits the current design: one process, rooms in memory, goroutines and timers as today.
- Cost to build: a Worker of a few dozen lines plus a `wrangler` config. The container
  reads the port from `PORT` and the allowed browser origin from `LUDO_ALLOWED_ORIGINS`
  (both already supported).
- Trade-offs: matches live in one container instance, so a restart or deploy drops
  running matches, and scaling out needs routing of a match to the instance that owns
  it (the same limit as today, see [architecture](architecture.md#known-limits-deliberately-out-of-scope)).
  Containers bill for the time the instance runs and may sleep when idle, so the first
  player after a quiet period waits for a cold start. Check the current beta status,
  limits and pricing before committing.
- Set `LUDO_OPEN_BROWSER=false` (already the default in the image) and
  `LUDO_ALLOWED_ORIGINS=your.domain` because the Worker may change the `Host` header the
  server sees, which would fail the default same-origin check.

### B. Rewrite on Durable Objects (TypeScript)

One Durable Object per match is the textbook Cloudflare fit: it is a single-threaded
actor with its own storage and alarms, which is the same shape as `room.Room`. The
WebSocket Hibernation API lets an idle match cost nothing, and a match can be placed
close to its players. Matchmaking would be one more Durable Object holding the queues.

- Best long-term fit for scale and cost, and no cold-start problem for matches.
- Cost to build: the engine (~400 lines of rules), the room actor, the matchmaker and the
  wire protocol have to be written again in TypeScript. The browser client is unchanged
  because the protocol stays the same.
- Risk: two implementations of the rules drifting apart. The golden test below exists to
  prevent that.

### C. Compile the Go code to WebAssembly and run it in a Worker

Possible for the pure engine (`internal/game` already builds for `GOOS=wasip1` and
`GOOS=js`, and CI checks it), but not for the server: goroutine-driven networking, timers
and the WebSocket library do not map onto the Workers runtime. You would still need a
JavaScript or TypeScript shell around the engine, and Go's Wasm output is large for a
Worker. This gets the downsides of B without its simplicity.

## Recommendation

1. **Ship A first.** It is the smallest change, keeps one codebase, and gets the game onto
   your domain. Good enough for a showcase and light real traffic.
2. **Move to B only if** you need scale to zero, many concurrent matches, or want the
   project to demonstrate Durable Objects. Port the engine first and prove it with the
   golden vectors; the browser client works unchanged.
3. **Skip C.**

## Portability groundwork already in the repo

| Piece | Why it helps |
|---|---|
| `internal/game` has no I/O, clock or goroutines, and builds for Wasm | The rules can be ported or embedded anywhere |
| `internal/game/testdata/golden.json` | Recorded games (dice, commands, exact final state). A TypeScript engine replays the same file and must match. Regenerate with `go test ./internal/game -run Golden -update` |
| `internal/proto` is the only package that knows the wire format | The protocol is documented in the README; clients do not care what runs behind it |
| Client uses `location.host`, `ws://` or `wss://` automatically | Works unchanged behind a custom domain with TLS |
| `PORT` and `LUDO_ALLOWED_ORIGINS` | What most hosts and reverse proxies need |
| `/healthz`, `/readyz`, SIGTERM drain | Platform health checks and rolling deploys |
| Auth is behind the `ws.Authenticator` interface | Swap the demo `?player=` login for a verified token before going public |

## Before going public on a domain

- Replace the demo login. Anyone can currently claim any name.
- Decide where results go: the in-memory store loses them on restart.
- Cloudflare Containers, Durable Objects and WebSocket limits and prices change, so
  confirm them in the official docs:
  [Containers](https://developers.cloudflare.com/containers/),
  [Durable Objects WebSockets](https://developers.cloudflare.com/durable-objects/best-practices/websockets/),
  [Workers limits](https://developers.cloudflare.com/workers/platform/limits/).
