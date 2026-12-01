// Package game is the pure Ludo rules engine.
//
// Rules (classic four-colour Ludo, see docs/rules.md):
//   - Roll a 6 to bring a token out of the yard onto your start square.
//   - A 6 earns another roll. Three 6s in a row forfeit the turn.
//   - Landing on an opponent token captures it (it returns to its yard),
//     unless the square is safe (start squares and star squares).
//   - A token needs an exact roll to reach home.
//   - First player to bring all four tokens home wins.
//
// It does no I/O, reads no clock and owns no goroutines. Randomness comes in
// through the Dice interface and time comes in as commands (CmdTimeout,
// CmdTimeLimit) sent by the room. That makes every game deterministic: the
// same dice sequence plus the same commands always produce the same result.
//
// The engine is NOT safe for concurrent use. It does not need to be: exactly
// one goroutine (the room actor) ever touches a Game.
package game

import "errors"

// Board geometry. Progress is relative to each colour's start square.
const (
	BaseProgress  = -1 // token is in the yard
	LastLoopSq    = 50 // last progress value on the shared 52-square loop
	HomeProgress  = 57 // token has finished
	loopSize      = 52
	TokensPerSeat = 4
)

// safeSquares are absolute loop squares where nobody can be captured:
// the four start squares and the four stars.
var safeSquares = [loopSize]bool{0: true, 8: true, 13: true, 21: true, 26: true, 34: true, 39: true, 47: true}

// Dice is the only source of randomness. Prod uses a seeded ChaCha8,
// tests use FixedDice.
type Dice interface{ Roll() int }

// Config holds the house-rule switches. DefaultConfig is the common
// "classic" variant described in docs/rules.md.
type Config struct {
	NeedSixToLeave   bool // a token leaves the yard only on a 6
	ExtraTurnCapture bool // capturing a token earns another roll
	ExtraTurnHome    bool // bringing a token home earns another roll
	MaxMissedTurns   int  // consecutive timeouts before forfeit
}

// DefaultConfig is the classic rule set.
func DefaultConfig() Config {
	return Config{NeedSixToLeave: true, ExtraTurnCapture: true, ExtraTurnHome: true, MaxMissedTurns: 3}
}

// WinReason says how a finished game ended, so clients can word the result.
type WinReason string

const (
	ReasonHome      WinReason = "home"       // all four tokens reached home
	ReasonForfeit   WinReason = "forfeit"    // every other player left or timed out
	ReasonTimeLimit WinReason = "time_limit" // match safety cap reached
)

type Phase uint8

const (
	AwaitingRoll Phase = iota
	AwaitingMove
	Finished
)

func (p Phase) String() string {
	switch p {
	case AwaitingRoll:
		return "awaiting_roll"
	case AwaitingMove:
		return "awaiting_move"
	default:
		return "finished"
	}
}

// Player is a plain value with no pointers: copying it is a safe snapshot
// and the GC never has to scan it.
type Player struct {
	ID     string
	Colour int     // 0..3, decides the start offset
	Tokens [4]int8 // array, not slice: fixed size, no aliasing, no heap
	Missed int     // consecutive turn timeouts
	Out    bool    // forfeited or left
}

type CmdKind uint8

const (
	CmdRoll CmdKind = iota
	CmdMove
	CmdTimeout   // turn timer fired; server plays for the current player
	CmdLeave     // player quits; forfeit
	CmdTimeLimit // match safety cap reached; the leader wins
)

// Command is the single input type. Version must equal Game.Version for
// Roll, Move and Timeout: that compare-and-swap makes retries idempotent and
// rejects intents made against an older state.
type Command struct {
	Kind    CmdKind
	Player  int // seat index
	Token   int // for CmdMove
	Version uint64
}

type EventKind uint8

const (
	EvRolled EventKind = iota
	EvMoved
	EvCaptured
	EvTurnPassed // no legal move or three sixes
	EvTurnChanged
	EvPlayerOut
	EvWon
)

var eventNames = [...]string{"rolled", "moved", "captured", "turn_passed", "turn_changed", "player_out", "won"}

func (k EventKind) String() string { return eventNames[k] }

// Event tells clients what happened so they can animate it.
type Event struct {
	Kind   EventKind
	Player int
	Token  int
	From   int
	To     int
	Dice   int
}

// Typed errors so the room can map them to wire error codes.
var (
	ErrFinished     = errors.New("game finished")
	ErrStaleVersion = errors.New("stale version")
	ErrNotYourTurn  = errors.New("not your turn")
	ErrWrongPhase   = errors.New("wrong phase")
	ErrIllegalMove  = errors.New("illegal move")
	ErrBadPlayer    = errors.New("unknown player")
)

type Game struct {
	cfg     Config
	dice    Dice
	Players []Player
	Turn    int // seat whose turn it is
	Phase   Phase
	Rolled  int    // current dice value while AwaitingMove
	Sixes   int    // consecutive sixes in this turn
	Version uint64 // bumps on every applied command
	Winner  int    // -1 until finished
	Reason  WinReason
}

// New creates a game for 2 to 4 players. Seats get opposite colours in 2p.
func New(cfg Config, playerIDs []string, dice Dice) (*Game, error) {
	n := len(playerIDs)
	if n < 2 || n > 4 {
		return nil, errors.New("need 2 to 4 players")
	}
	colours := [][]int{2: {0, 2}, 3: {0, 1, 2}, 4: {0, 1, 2, 3}}[n]
	g := &Game{cfg: cfg, dice: dice, Players: make([]Player, n), Winner: -1}
	for i, id := range playerIDs {
		g.Players[i] = Player{ID: id, Colour: colours[i], Tokens: [4]int8{-1, -1, -1, -1}}
	}
	return g, nil
}

// MaxMissedTurns is the number of consecutive timeouts that forfeits a player.
func (g *Game) MaxMissedTurns() int { return g.cfg.MaxMissedTurns }

// Home counts the tokens a seat has brought home. It is derived from the
// board, never stored, so it cannot drift.
func (g *Game) Home(seat int) int {
	n := 0
	for _, t := range g.Players[seat].Tokens {
		if t == HomeProgress {
			n++
		}
	}
	return n
}

// Progress is the total distance covered by a seat's tokens; yard tokens count 0.
func (g *Game) Progress(seat int) int {
	s := 0
	for _, t := range g.Players[seat].Tokens {
		if t > 0 {
			s += int(t)
		}
	}
	return s
}

// Apply validates and applies one command. It never panics on bad input.
func (g *Game) Apply(c Command) ([]Event, error) {
	if g.Phase == Finished {
		return nil, ErrFinished
	}
	if c.Player < 0 || c.Player >= len(g.Players) {
		return nil, ErrBadPlayer
	}
	if c.Kind != CmdLeave && c.Kind != CmdTimeLimit && c.Version != g.Version {
		return nil, ErrStaleVersion
	}
	events := make([]Event, 0, 4) // preallocate: a turn produces a handful of events

	switch c.Kind {
	case CmdRoll, CmdMove:
		if c.Player != g.Turn {
			return nil, ErrNotYourTurn
		}
		var err error
		if c.Kind == CmdRoll {
			events, err = g.roll(events)
		} else {
			events, err = g.move(events, c.Token)
		}
		if err != nil {
			return nil, err
		}
		g.Players[c.Player].Missed = 0 // c.Player, not g.Turn: the turn may have just passed on
	case CmdTimeout:
		events = g.timeout(events)
	case CmdLeave:
		events = g.forfeit(events, c.Player)
	case CmdTimeLimit:
		events = g.finish(events, g.leader(), ReasonTimeLimit)
	}
	g.Version++
	return events, nil
}

func (g *Game) roll(ev []Event) ([]Event, error) {
	if g.Phase != AwaitingRoll {
		return nil, ErrWrongPhase
	}
	d := g.dice.Roll()
	ev = append(ev, Event{Kind: EvRolled, Player: g.Turn, Dice: d})
	if d != 6 {
		g.Sixes = 0 // the streak must be consecutive
	} else {
		g.Sixes++
		if g.Sixes == 3 { // third six in a row: turn ends, roll not played
			ev = append(ev, Event{Kind: EvTurnPassed, Player: g.Turn, Dice: d})
			return g.nextTurn(ev), nil
		}
	}
	if len(g.LegalTokens(d)) == 0 {
		ev = append(ev, Event{Kind: EvTurnPassed, Player: g.Turn, Dice: d})
		return g.nextTurn(ev), nil
	}
	g.Rolled = d
	g.Phase = AwaitingMove
	return ev, nil
}

func (g *Game) move(ev []Event, token int) ([]Event, error) {
	if g.Phase != AwaitingMove {
		return nil, ErrWrongPhase
	}
	if token < 0 || token >= TokensPerSeat || !g.canMove(g.Turn, token, g.Rolled) {
		return nil, ErrIllegalMove
	}
	p := &g.Players[g.Turn]
	from := int(p.Tokens[token])
	to := from + g.Rolled
	if from == BaseProgress {
		to = 0
	}
	p.Tokens[token] = int8(to)
	ev = append(ev, Event{Kind: EvMoved, Player: g.Turn, Token: token, From: from, To: to, Dice: g.Rolled})

	captured := false
	if to <= LastLoopSq {
		ev, captured = g.capture(ev, g.Turn, g.absSquare(g.Turn, to))
	}
	if g.Home(g.Turn) == TokensPerSeat {
		return g.finish(ev, g.Turn, ReasonHome), nil
	}
	extra := g.Rolled == 6 ||
		(captured && g.cfg.ExtraTurnCapture) ||
		(to == HomeProgress && g.cfg.ExtraTurnHome)
	if extra { // same player rolls again
		g.Rolled, g.Phase = 0, AwaitingRoll
		return ev, nil
	}
	return g.nextTurn(ev), nil
}

// capture sends every opponent token on an unsafe square back to the yard
// (there are no blockades, so stacked tokens are all captured) and reports
// whether anything was captured.
func (g *Game) capture(ev []Event, mover, sq int) ([]Event, bool) {
	if safeSquares[sq] {
		return ev, false
	}
	hit := false
	for i := range g.Players {
		if i == mover || g.Players[i].Out {
			continue
		}
		for t, prog := range g.Players[i].Tokens {
			if prog >= 0 && int(prog) <= LastLoopSq && g.absSquare(i, int(prog)) == sq {
				g.Players[i].Tokens[t] = BaseProgress
				hit = true
				ev = append(ev, Event{Kind: EvCaptured, Player: i, Token: t, From: int(prog), To: BaseProgress})
			}
		}
	}
	return ev, hit
}

// timeout plays for the current player and counts a missed turn.
func (g *Game) timeout(ev []Event) []Event {
	seat := g.Turn
	g.Players[seat].Missed++
	if g.Players[seat].Missed >= g.cfg.MaxMissedTurns {
		return g.forfeit(ev, seat)
	}
	if g.Phase == AwaitingRoll {
		ev, _ = g.roll(ev) // cannot fail: phase checked
	}
	if g.Phase == AwaitingMove && g.Turn == seat {
		ev, _ = g.move(ev, g.autoPick())
	}
	return ev
}

// autoPick: prefer a capture, else the most advanced legal token.
func (g *Game) autoPick() int {
	legal := g.LegalTokens(g.Rolled)
	best, bestProg := legal[0], -2
	for _, t := range legal {
		from := int(g.Players[g.Turn].Tokens[t])
		to := from + g.Rolled
		if from == BaseProgress {
			to = 0
		}
		if to <= LastLoopSq && g.wouldCapture(g.Turn, g.absSquare(g.Turn, to)) {
			return t
		}
		if from > bestProg {
			best, bestProg = t, from
		}
	}
	return best
}

func (g *Game) wouldCapture(mover, sq int) bool {
	if safeSquares[sq] {
		return false
	}
	for i := range g.Players {
		if i == mover || g.Players[i].Out {
			continue
		}
		for _, prog := range g.Players[i].Tokens {
			if prog >= 0 && int(prog) <= LastLoopSq && g.absSquare(i, int(prog)) == sq {
				return true
			}
		}
	}
	return false
}

func (g *Game) forfeit(ev []Event, seat int) []Event {
	if g.Players[seat].Out {
		return ev
	}
	g.Players[seat].Out = true
	ev = append(ev, Event{Kind: EvPlayerOut, Player: seat})
	active, last := 0, -1
	for i := range g.Players {
		if !g.Players[i].Out {
			active, last = active+1, i
		}
	}
	if active == 1 {
		return g.finish(ev, last, ReasonForfeit)
	}
	if seat == g.Turn {
		return g.nextTurn(ev)
	}
	return ev
}

func (g *Game) finish(ev []Event, winner int, why WinReason) []Event {
	g.Phase, g.Winner, g.Rolled, g.Reason = Finished, winner, 0, why
	return append(ev, Event{Kind: EvWon, Player: winner})
}

// leader returns the active seat with the most tokens home, then the most
// progress; ties go to the lower seat. Used only by the match time cap.
func (g *Game) leader() int {
	best, bestKey := -1, -1
	for i := range g.Players {
		if key := g.Home(i)*1000 + g.Progress(i); !g.Players[i].Out && key > bestKey {
			best, bestKey = i, key
		}
	}
	return best
}

func (g *Game) nextTurn(ev []Event) []Event {
	n := len(g.Players)
	for i := 1; i <= n; i++ {
		next := (g.Turn + i) % n
		if !g.Players[next].Out {
			g.Turn = next
			break
		}
	}
	g.Phase, g.Rolled, g.Sixes = AwaitingRoll, 0, 0
	return append(ev, Event{Kind: EvTurnChanged, Player: g.Turn})
}

// LegalTokens lists the tokens the current player may move with dice d.
func (g *Game) LegalTokens(d int) []int {
	var out []int
	for t := 0; t < TokensPerSeat; t++ {
		if g.canMove(g.Turn, t, d) {
			out = append(out, t)
		}
	}
	return out
}

func (g *Game) canMove(seat, token, d int) bool {
	p := int(g.Players[seat].Tokens[token])
	switch p {
	case BaseProgress:
		return d == 6 || !g.cfg.NeedSixToLeave
	case HomeProgress:
		return false
	default:
		return p+d <= HomeProgress // exact landing on home, no overshoot
	}
}

func (g *Game) absSquare(seat, progress int) int {
	return (g.Players[seat].Colour*13 + progress) % loopSize
}
