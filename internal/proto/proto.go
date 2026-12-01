// Package proto owns the wire format. Swapping JSON for protobuf later
// changes only this package; the room and engine never see encoding.
package proto

import (
	"encoding/json"

	"github.com/rishirajpal01/ludo/internal/game"
)

// In is every client -> server message. Unknown types are rejected.
type In struct {
	Type  string `json:"type"` // queue | roll | move | resume
	Mode  string `json:"mode,omitempty"`
	Room  string `json:"room,omitempty"`
	V     uint64 `json:"v"`
	Token int    `json:"token"`
}

type PlayerState struct {
	ID     string  `json:"id"`
	Colour int     `json:"colour"`
	Tokens [4]int8 `json:"tokens"`
	Home   int     `json:"home"` // tokens that reached home
	Online bool    `json:"online"`
	Out    bool    `json:"out"`
	Missed int     `json:"missed"` // consecutive timed-out turns
}

type Event struct {
	Kind   string `json:"kind"`
	Player int    `json:"player"`
	Token  int    `json:"token,omitempty"`
	From   int    `json:"from,omitempty"`
	To     int    `json:"to,omitempty"`
	Dice   int    `json:"dice,omitempty"`
}

// State is a full snapshot. Sent on every change, so a missed message,
// a reconnect and a slow-client kick all heal the same way.
type State struct {
	Type       string        `json:"type"` // "state"
	Room       string        `json:"room"`
	V          uint64        `json:"v"`
	Phase      string        `json:"phase"`
	Turn       int           `json:"turn"`
	Rolled     int           `json:"rolled,omitempty"`
	Legal      []int         `json:"legal,omitempty"` // tokens the current player may move
	TurnEndsAt int64         `json:"turnEndsAt"`      // unix ms, server truth for the countdown
	Winner     int           `json:"winner"`
	MaxMissed  int           `json:"maxMissed"`        // missed turns that forfeit
	Reason     string        `json:"reason,omitempty"` // home | forfeit | time_limit, once finished
	Players    []PlayerState `json:"players"`
	Events     []Event       `json:"events,omitempty"`
}

type Matched struct {
	Type string `json:"type"` // "matched"
	Room string `json:"room"`
	Seat int    `json:"seat"`
}

type Error struct {
	Type string `json:"type"` // "error"
	Code string `json:"code"`
	V    uint64 `json:"v"`
}

// EncodeState marshals once; the room fans the same bytes out to every seat.
func EncodeState(room string, g *game.Game, online []bool, events []game.Event, turnEndsAt int64) []byte {
	s := State{Type: "state", Room: room, V: g.Version, Phase: g.Phase.String(), Turn: g.Turn,
		Rolled: g.Rolled, TurnEndsAt: turnEndsAt, Winner: g.Winner, Reason: string(g.Reason), MaxMissed: g.MaxMissedTurns(),
		Players: make([]PlayerState, len(g.Players)), Events: make([]Event, len(events))}
	if g.Phase == game.AwaitingMove {
		s.Legal = g.LegalTokens(g.Rolled)
	}
	for i, p := range g.Players {
		s.Players[i] = PlayerState{ID: p.ID, Colour: p.Colour, Tokens: p.Tokens, Home: g.Home(i), Online: online[i], Out: p.Out, Missed: p.Missed}
	}
	for i, e := range events {
		s.Events[i] = Event{Kind: e.Kind.String(), Player: e.Player, Token: e.Token, From: e.From, To: e.To, Dice: e.Dice}
	}
	return mustMarshal(s)
}

func EncodeMatched(room string, seat int) []byte {
	return mustMarshal(Matched{Type: "matched", Room: room, Seat: seat})
}

func EncodeError(code string, v uint64) []byte {
	return mustMarshal(Error{Type: "error", Code: code, V: v})
}

// mustMarshal: these structs contain only plain types, so Marshal cannot fail.
func mustMarshal(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
