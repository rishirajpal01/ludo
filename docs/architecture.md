# Architecture

```
 browser / any WebSocket client
            |  JSON over WebSocket (/ws)
            v
  +---------------------+       +-------------+
  |  ws.Gateway         | queue |  match      |  creates   +---------------+
  |  read + write pump  |------>|  Matchmaker |----------->| room.Manager  |
  |  per connection     |       +-------------+            +-------+-------+
  +----------+----------+                                          | one goroutine
             | roll / move / resume / leave                        v per match
             +---------------------------------------------> room.Room
                                                              |  owns game.Game
                                                              |  owns turn timer
                                                              v
                                                        store.Writer -> ResultStore
```

## Packages

| Package | Job |
|---|---|
| `internal/game` | Pure rules engine. No I/O, no clock, no goroutines. Dice come in through an interface, time comes in as commands. |
| `internal/room` | One goroutine ("actor") per match. Owns the game, the turn timer and the player connections. |
| `internal/match` | FIFO matchmaker per mode (2p, 3p, 4p). One goroutine owns the queues. |
| `internal/ws` | WebSocket gateway: upgrade, auth, read and write pumps, rate limit, routing. |
| `internal/proto` | Wire format. The only package that knows about JSON. |
| `internal/store` | Bounded async writer that persists finished matches (in-memory store by default). |
| `internal/config` | Flags and `LUDO_*` environment variables. |
| `web` | Embedded single-file browser client. |
| `cmd/server` | Composition root: builds and wires everything by hand, owns shutdown. |

## Design decisions

**The engine is deterministic.** `Game.Apply(Command)` is the only way to change
state. Given the same dice sequence and commands you always get the same game.
Tests use `FixedDice`; production uses a per-match ChaCha8 stream seeded from
`crypto/rand`. The seed is stored with the result so a finished match can be
replayed.

**One goroutine per match, no locks inside it.** The room goroutine is the only
code that touches the game, so there is no shared mutable state to protect.
Connections talk to it through a bounded inbox; a full inbox returns `busy`
instead of blocking the read loop.

**Versioned commands make retries safe.** Every command carries the state
version the client saw. The engine rejects any command whose version is not the
current one (`stale_version`), so a double click or a network retry applies at
most once.

**The server is authoritative.** The room decides who you are (never the
client), the engine validates every move, and the server rolls the dice.

**Full snapshots on every change.** Each update contains the whole game state
plus the events that just happened. A reconnect, a dropped message or a
slow-client kick all heal the same way, and clients stay stateless.

**One name, one connection.** A name already waiting in the queue is rejected with
`name_taken`, and queueing while you are already in a running match puts you back in
that match instead of starting a second one. Closing a stale socket only removes its
own queue entry, never a newer connection's.

**Slow clients are kicked, not waited for.** Each connection has a small send
buffer. If it fills the connection is closed; the client reconnects and gets a
fresh snapshot. A room never blocks on a network write.

**Timers, not heartbeats, handle absent players.** A disconnected player just
stops acting; the turn timer plays for them and 3 missed turns forfeit.

**Why gorilla/websocket?** Go's standard library has no server-side WebSocket,
and the protocol (framing, masking, ping/pong, close handshake) is not a good
place to reinvent. It is the only third-party dependency.

## Graceful shutdown

On SIGINT or SIGTERM the server:

1. stops matchmaking and flips `/readyz` to 503 so a load balancer drains it;
2. lets running matches finish, up to `LUDO_DRAIN_TIMEOUT`;
3. cancels any remaining rooms and waits for their goroutines;
4. shuts the HTTP listeners and closes every WebSocket (`http.Server.Shutdown`
   does not touch upgraded connections, so the gateway tracks them itself);
5. flushes the result queue and exits.

A second signal during the drain kills the process immediately.

## Operations

- `GET /healthz` is liveness, `GET /readyz` is readiness (503 while draining).
- The admin listener (default `127.0.0.1:6060`, disable with an empty value)
  serves `/debug/pprof` and `/debug/vars` (includes `active_rooms`).
- Logs are structured JSON on stdout.

## Known limits (deliberately out of scope)

- **Auth is a demo.** The player id is the `?player=` query parameter, so anyone
  can claim any name. Replace `ws.DevAuth` with a JWT or session authenticator.
- **State is in memory.** A restart loses running matches and results. The
  `store.ResultStore` interface is the seam for Postgres.
- **Single process.** Scaling out needs a room lease (for example in Redis) and
  matchmaking routed to the node that owns the room.
- **Browsers need the right origin.** By default a WebSocket is accepted only from the page's own origin; behind a proxy set `LUDO_ALLOWED_ORIGINS`.
- **No bots**, so a match needs real players (two browser tabs work).
