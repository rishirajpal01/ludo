package proto

import (
	"encoding/json"
	"testing"

	"github.com/rishirajpal01/ludo/internal/game"
)

func TestEncodeStateShape(t *testing.T) {
	g, _ := game.New(game.DefaultConfig(), []string{"a", "b"}, &game.FixedDice{Seq: []int{6}})
	g.Apply(game.Command{Kind: game.CmdRoll, Player: 0, Version: 0})
	var s State
	if err := json.Unmarshal(EncodeState("r1", g, []bool{true, false}, nil, 123), &s); err != nil {
		t.Fatal(err)
	}
	if s.Type != "state" || s.Phase != "awaiting_move" || s.Rolled != 6 || len(s.Players) != 2 {
		t.Fatalf("unexpected state: %+v", s)
	}
	if len(s.Legal) == 0 {
		t.Fatal("legal tokens must be listed while awaiting a move")
	}
	if s.Players[1].Online || !s.Players[0].Online {
		t.Fatal("online flags lost")
	}
}
