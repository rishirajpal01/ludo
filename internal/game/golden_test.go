package game

import (
	"encoding/json"
	"flag"
	"math/rand/v2"
	"os"
	"reflect"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/golden.json")

// golden is one recorded game: the dice that were rolled, the commands that
// were played and the exact final state. Any other implementation of these
// rules (for example a TypeScript port for a Durable Object) can replay the
// same file and must reach the same result. See docs/cloudflare.md.
type golden struct {
	Players []string `json:"players"`
	Dice    []int    `json:"dice"`
	Steps   []step   `json:"steps"`
	Final   final    `json:"final"`
}

type step struct {
	Cmd   string `json:"cmd"` // roll | move
	Seat  int    `json:"seat"`
	Token int    `json:"token,omitempty"`
}

type final struct {
	Tokens  [][4]int8 `json:"tokens"`
	Winner  int       `json:"winner"`
	Reason  string    `json:"reason"`
	Version uint64    `json:"version"`
}

func record(seed uint64, n int) golden {
	rnd := rand.New(rand.NewPCG(seed, 1))
	ids := []string{"a", "b", "c", "d"}[:n]
	var dice []int
	rec := &recordingDice{r: rnd, out: &dice}
	g, _ := New(DefaultConfig(), ids, rec)
	gd := golden{Players: ids}
	for g.Phase != Finished {
		if g.Phase == AwaitingRoll {
			gd.Steps = append(gd.Steps, step{Cmd: "roll", Seat: g.Turn})
			g.Apply(Command{Kind: CmdRoll, Player: g.Turn, Version: g.Version})
			continue
		}
		legal := g.LegalTokens(g.Rolled)
		tok := legal[int(rnd.Uint32())%len(legal)]
		gd.Steps = append(gd.Steps, step{Cmd: "move", Seat: g.Turn, Token: tok})
		g.Apply(Command{Kind: CmdMove, Player: g.Turn, Token: tok, Version: g.Version})
	}
	gd.Dice = dice
	for _, p := range g.Players {
		gd.Final.Tokens = append(gd.Final.Tokens, p.Tokens)
	}
	gd.Final.Winner, gd.Final.Reason, gd.Final.Version = g.Winner, string(g.Reason), g.Version
	return gd
}

type recordingDice struct {
	r   *rand.Rand
	out *[]int
}

func (d *recordingDice) Roll() int { v := d.r.IntN(6) + 1; *d.out = append(*d.out, v); return v }

func replay(gd golden) golden {
	g, _ := New(DefaultConfig(), gd.Players, &FixedDice{Seq: gd.Dice})
	for _, s := range gd.Steps {
		k := CmdRoll
		if s.Cmd == "move" {
			k = CmdMove
		}
		if _, err := g.Apply(Command{Kind: k, Player: s.Seat, Token: s.Token, Version: g.Version}); err != nil {
			panic(err)
		}
	}
	out := golden{Players: gd.Players, Dice: gd.Dice, Steps: gd.Steps}
	for _, p := range g.Players {
		out.Final.Tokens = append(out.Final.Tokens, p.Tokens)
	}
	out.Final.Winner, out.Final.Reason, out.Final.Version = g.Winner, string(g.Reason), g.Version
	return out
}

func TestGoldenGames(t *testing.T) {
	const path = "testdata/golden.json"
	if *update {
		var games []golden
		for i, n := range []int{2, 2, 2, 3, 4} {
			games = append(games, record(uint64(i+1), n))
		}
		out := []byte("[\n") // one game per line keeps the file small and diffs readable
		for i, gd := range games {
			b, _ := json.Marshal(gd)
			out = append(out, b...)
			if i < len(games)-1 {
				out = append(out, ',')
			}
			out = append(out, '\n')
		}
		out = append(out, "]\n"...)
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, out, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run: go test ./internal/game -run Golden -update)", err)
	}
	var games []golden
	if err := json.Unmarshal(raw, &games); err != nil {
		t.Fatal(err)
	}
	if len(games) == 0 {
		t.Fatal("no golden games")
	}
	for i, gd := range games {
		if got := replay(gd); !reflect.DeepEqual(got.Final, gd.Final) {
			t.Errorf("game %d: rules changed.\n got  %+v\n want %+v\nIf intentional, regenerate with -update and port the change.", i, got.Final, gd.Final)
		}
	}
}
