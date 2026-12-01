// Package room runs one goroutine per match (the actor). That goroutine is
// the only code that touches the match's game state, timers and senders, so
// none of them need locks.
package room

import (
	"context"
	"errors"
	"log/slog"
	"runtime/debug"
	"time"

	"github.com/rishirajpal01/ludo/internal/game"
	"github.com/rishirajpal01/ludo/internal/proto"
)

// Sender is defined here, where it is consumed. *ws.Client satisfies it
// implicitly; room never imports ws. Send MUST be non-blocking.
type Sender interface {
	Send(msg []byte) bool // false = client is gone or too slow
	Close()
}

// ResultSink receives finished matches. Submit MUST be non-blocking:
// a room never waits on a database.
type ResultSink interface {
	Submit(Result)
}

type Result struct {
	RoomID   string
	Players  []string
	Home     []int // tokens home per player
	Winner   string
	DiceSeed [32]byte
	Started  time.Time
	Ended    time.Time
}

// Seat pairs a player with their current connection.
type Seat struct {
	PlayerID string
	Sender   Sender
}

type InKind uint8

const (
	InCommand InKind = iota // roll or move
	InAttach                // (re)connect: swap in a new sender, send snapshot
	InLeave                 // player quits the match
)

type Inbound struct {
	Kind     InKind
	PlayerID string
	Cmd      game.Command // Kind, Token, Version from the client; Player is filled by the room
	Sender   Sender
}

type Config struct {
	TurnTimeout time.Duration // per turn, including a small network grace
	MaxDuration time.Duration // safety cap: highest score wins
	InboxSize   int
}

type Room struct {
	id      string
	cfg     Config
	game    *game.Game
	seed    [32]byte
	seats   map[string]int // playerID -> seat index
	senders []Sender       // index = seat; nil = offline
	inbox   chan Inbound
	sink    ResultSink
	log     *slog.Logger
	started time.Time

	turnTimer    *time.Timer
	armedVersion uint64 // version the turn timer was armed for
	turnEndsAt   time.Time
}

func New(id string, cfg Config, gcfg game.Config, seats []Seat, dice game.Dice, seed [32]byte, sink ResultSink, log *slog.Logger) (*Room, error) {
	ids := make([]string, len(seats))
	r := &Room{id: id, cfg: cfg, seed: seed, seats: make(map[string]int, len(seats)),
		senders: make([]Sender, len(seats)), inbox: make(chan Inbound, cfg.InboxSize),
		sink: sink, log: log.With("room", id)}
	for i, s := range seats {
		ids[i] = s.PlayerID
		r.seats[s.PlayerID] = i
		r.senders[i] = s.Sender
	}
	g, err := game.New(gcfg, ids, dice)
	if err != nil {
		return nil, err
	}
	r.game = g
	return r, nil
}

func (r *Room) ID() string { return r.id }

// Players lists the seated player ids. The seat map never changes after New,
// so this is safe to call from any goroutine.
func (r *Room) Players() []string {
	ids := make([]string, 0, len(r.seats))
	for id := range r.seats {
		ids = append(ids, id)
	}
	return ids
}

// Submit is called from read-pump goroutines. Non-blocking: if the inbox is
// full the caller gets false and replies "busy" instead of stalling its
// read loop (which would also stop ping handling).
func (r *Room) Submit(in Inbound) bool {
	select {
	case r.inbox <- in:
		return true
	default:
		return false
	}
}

// Run is the actor loop. It returns when the game finishes or ctx is cancelled.
func (r *Room) Run(ctx context.Context) {
	r.started = time.Now()
	r.turnTimer = time.NewTimer(r.cfg.TurnTimeout) // one timer per room, Reset per turn
	capTimer := time.NewTimer(r.cfg.MaxDuration)
	defer func() {
		// Recover first so one room's bug can't kill every other match.
		if p := recover(); p != nil {
			r.log.Error("room panic", "panic", p, "stack", string(debug.Stack()))
		}
		r.turnTimer.Stop()
		capTimer.Stop()
	}()

	r.armTurnTimer()
	for i, s := range r.senders {
		if s != nil {
			s.Send(proto.EncodeMatched(r.id, i))
		}
	}
	r.broadcast(nil)

	for r.game.Phase != game.Finished {
		select {
		case in := <-r.inbox:
			r.handle(in)
		case <-r.turnTimer.C:
			r.apply(-1, game.Command{Kind: game.CmdTimeout, Player: r.game.Turn, Version: r.armedVersion})
		case <-capTimer.C:
			r.apply(-1, game.Command{Kind: game.CmdTimeLimit})
		case <-ctx.Done():
			return // shutdown: in-flight match is abandoned (v1 tradeoff)
		}
	}
	r.submitResult()
}

func (r *Room) handle(in Inbound) {
	seat, ok := r.seats[in.PlayerID]
	if !ok { // not seated here: reject, don't trust the client's room id
		if in.Sender != nil {
			in.Sender.Send(proto.EncodeError("not_in_room", 0))
		}
		return
	}
	switch in.Kind {
	case InAttach:
		if old := r.senders[seat]; old != nil && old != in.Sender {
			old.Close() // last connection wins
		}
		r.senders[seat] = in.Sender
		r.sendTo(seat, proto.EncodeMatched(r.id, seat))
		r.sendTo(seat, r.snapshot(nil))
	case InLeave:
		r.apply(seat, game.Command{Kind: game.CmdLeave, Player: seat})
	case InCommand:
		cmd := in.Cmd
		cmd.Player = seat // the room decides who you are, never the client
		r.apply(seat, cmd)
	}
}

// apply runs one command through the engine and broadcasts the result.
// seat is -1 for server-generated commands (timeouts, cap).
func (r *Room) apply(seat int, cmd game.Command) {
	before := r.game.Version
	events, err := r.game.Apply(cmd)
	if err != nil {
		if seat >= 0 {
			r.sendTo(seat, proto.EncodeError(errCode(err), r.game.Version))
			r.sendTo(seat, r.snapshot(nil)) // let the client resync
		}
		return
	}
	if r.game.Version != before && r.game.Phase != game.Finished {
		r.armTurnTimer()
	}
	r.broadcast(events)
}

func (r *Room) armTurnTimer() {
	// Go 1.23+ (go.mod >= 1.23): Reset guarantees no stale tick is delivered
	// afterwards, so no drain dance. armedVersion is a second safety net:
	// a timeout for an older version is rejected by the engine as stale.
	r.turnTimer.Reset(r.cfg.TurnTimeout)
	r.armedVersion = r.game.Version
	r.turnEndsAt = time.Now().Add(r.cfg.TurnTimeout)
}

func (r *Room) snapshot(events []game.Event) []byte {
	online := make([]bool, len(r.senders))
	for i, s := range r.senders {
		online[i] = s != nil
	}
	return proto.EncodeState(r.id, r.game, online, events, r.turnEndsAt.UnixMilli())
}

// broadcast encodes once and fans the same bytes out. Nobody mutates msg
// after this point, so sharing it across write pumps is safe.
func (r *Room) broadcast(events []game.Event) {
	msg := r.snapshot(events)
	for i := range r.senders {
		r.sendTo(i, msg)
	}
}

// sendTo never blocks. A failed send means the client is gone or too slow:
// mark the seat offline. The turn timer then plays for them, and 3 missed
// turns forfeit, so disconnects need no extra timer.
func (r *Room) sendTo(seat int, msg []byte) {
	if s := r.senders[seat]; s != nil && !s.Send(msg) {
		r.senders[seat] = nil
	}
}

func (r *Room) submitResult() {
	res := Result{RoomID: r.id, DiceSeed: r.seed, Started: r.started, Ended: time.Now()}
	for i, p := range r.game.Players {
		res.Players = append(res.Players, p.ID)
		res.Home = append(res.Home, r.game.Home(i))
	}
	if w := r.game.Winner; w >= 0 {
		res.Winner = r.game.Players[w].ID
	}
	r.sink.Submit(res)
}

func errCode(err error) string {
	switch {
	case errors.Is(err, game.ErrStaleVersion):
		return "stale_version"
	case errors.Is(err, game.ErrNotYourTurn):
		return "not_your_turn"
	case errors.Is(err, game.ErrWrongPhase):
		return "wrong_phase"
	case errors.Is(err, game.ErrIllegalMove):
		return "illegal_move"
	case errors.Is(err, game.ErrFinished):
		return "finished"
	default:
		return "bad_request"
	}
}
