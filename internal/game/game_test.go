package game

import (
	"errors"
	"testing"
)

func newGame(t *testing.T, n int, dice ...int) *Game {
	t.Helper()
	ids := []string{"a", "b", "c", "d"}[:n]
	g, err := New(DefaultConfig(), ids, &FixedDice{Seq: dice})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// do applies a command at the current version and fails the test on error.
func do(t *testing.T, g *Game, kind CmdKind, seat, token int) []Event {
	t.Helper()
	ev, err := g.Apply(Command{Kind: kind, Player: seat, Token: token, Version: g.Version})
	if err != nil {
		t.Fatalf("apply %v seat %d token %d: %v", kind, seat, token, err)
	}
	return ev
}

func TestNeedSixToLeaveBase(t *testing.T) {
	g := newGame(t, 2, 3)
	do(t, g, CmdRoll, 0, 0)
	if g.Turn != 1 || g.Phase != AwaitingRoll {
		t.Fatalf("a 3 with all tokens in base should pass the turn, got turn=%d phase=%v", g.Turn, g.Phase)
	}
}

func TestSixGivesExtraRoll(t *testing.T) {
	g := newGame(t, 2, 6, 4)
	do(t, g, CmdRoll, 0, 0)
	do(t, g, CmdMove, 0, 0)
	if g.Turn != 0 || g.Phase != AwaitingRoll {
		t.Fatalf("six should give the same player another roll")
	}
	do(t, g, CmdRoll, 0, 0)
	do(t, g, CmdMove, 0, 0)
	if g.Players[0].Tokens[0] != 4 || g.Turn != 1 {
		t.Fatalf("want token at 4, turn 1; got %d %d", g.Players[0].Tokens[0], g.Turn)
	}
}

func TestThreeSixesEndTurn(t *testing.T) {
	g := newGame(t, 2, 6, 6, 6)
	do(t, g, CmdRoll, 0, 0)
	do(t, g, CmdMove, 0, 0) // token 0 out
	do(t, g, CmdRoll, 0, 0)
	do(t, g, CmdMove, 0, 0) // token 0 to 6
	before := g.Players[0].Tokens
	do(t, g, CmdRoll, 0, 0) // third six
	if g.Turn != 1 || g.Players[0].Tokens != before {
		t.Fatalf("third six must end the turn without a move")
	}
}

func TestExactFinishRequired(t *testing.T) {
	g := newGame(t, 2, 5)
	g.Players[0].Tokens = [4]int8{55, -1, -1, -1}
	do(t, g, CmdRoll, 0, 0)
	if g.Turn != 1 {
		t.Fatalf("55+5 overshoots 57, so no legal move and the turn passes")
	}
}

func TestCaptureSendsHomeAndGivesExtraTurn(t *testing.T) {
	g := newGame(t, 2, 2)
	// Seat 0 (colour 0) token at progress 1 -> abs 1. Seat 1 (colour 2, offset 26)
	// token at progress 29 -> abs (26+29)%52 = 3. Moving seat 0 by 2 lands on 3.
	g.Players[0].Tokens = [4]int8{1, -1, -1, -1}
	g.Players[1].Tokens = [4]int8{29, -1, -1, -1}
	do(t, g, CmdRoll, 0, 0)
	ev := do(t, g, CmdMove, 0, 0)
	if g.Players[1].Tokens[0] != BaseProgress {
		t.Fatal("opponent token should be captured")
	}
	if ev[len(ev)-1].Kind != EvCaptured {
		t.Fatalf("expected a captured event, got %v", ev)
	}
	if g.Turn != 0 || g.Phase != AwaitingRoll {
		t.Fatal("a capture earns another roll")
	}
}

func TestCaptureExtraTurnCanBeDisabled(t *testing.T) {
	g := newGame(t, 2, 2)
	g.cfg.ExtraTurnCapture = false
	g.Players[0].Tokens = [4]int8{1, -1, -1, -1}
	g.Players[1].Tokens = [4]int8{29, -1, -1, -1}
	do(t, g, CmdRoll, 0, 0)
	do(t, g, CmdMove, 0, 0)
	if g.Turn != 1 {
		t.Fatal("with the house rule off the turn passes")
	}
}

func TestReachingHomeGivesExtraTurn(t *testing.T) {
	g := newGame(t, 2, 2)
	g.Players[0].Tokens = [4]int8{55, 10, -1, -1}
	do(t, g, CmdRoll, 0, 0)
	do(t, g, CmdMove, 0, 0)
	if g.Players[0].Tokens[0] != HomeProgress || g.Turn != 0 || g.Phase != AwaitingRoll {
		t.Fatalf("home should earn another roll: %v turn=%d", g.Players[0].Tokens, g.Turn)
	}
}

func TestNoCaptureInHomeColumn(t *testing.T) {
	g := newGame(t, 2, 1)
	// Both tokens sit in their own private home columns: never capturable.
	g.Players[0].Tokens = [4]int8{50, -1, -1, -1}
	g.Players[1].Tokens = [4]int8{51, -1, -1, -1}
	do(t, g, CmdRoll, 0, 0)
	do(t, g, CmdMove, 0, 0)
	if g.Players[1].Tokens[0] != 51 {
		t.Fatal("home column tokens are untouchable")
	}
}

func TestSixesMustBeConsecutive(t *testing.T) {
	g := newGame(t, 2, 6, 3, 6, 6)
	g.Players[0].Tokens = [4]int8{10, -1, -1, -1}
	do(t, g, CmdRoll, 0, 0) // 6
	do(t, g, CmdMove, 0, 0)
	do(t, g, CmdRoll, 0, 0) // 3: streak broken, move passes the turn
	do(t, g, CmdMove, 0, 0)
	if g.Turn != 1 || g.Sixes != 0 {
		t.Fatalf("turn=%d sixes=%d", g.Turn, g.Sixes)
	}
}

func TestNoCaptureOnSafeSquare(t *testing.T) {
	g := newGame(t, 2, 2)
	// Land on abs 8 (a star). Seat 1 token at progress 34 -> (26+34)%52 = 8.
	g.Players[0].Tokens = [4]int8{6, -1, -1, -1}
	g.Players[1].Tokens = [4]int8{34, -1, -1, -1}
	do(t, g, CmdRoll, 0, 0)
	do(t, g, CmdMove, 0, 0)
	if g.Players[1].Tokens[0] != 34 {
		t.Fatal("no capture on a safe square")
	}
}

func TestAllFourHomeWins(t *testing.T) {
	g := newGame(t, 2, 4)
	g.Players[0].Tokens = [4]int8{53, HomeProgress, HomeProgress, HomeProgress}
	do(t, g, CmdRoll, 0, 0)
	ev := do(t, g, CmdMove, 0, 0)
	if g.Phase != Finished || g.Winner != 0 || ev[len(ev)-1].Kind != EvWon {
		t.Fatalf("fourth token home must win immediately: phase=%v winner=%d", g.Phase, g.Winner)
	}
	if _, err := g.Apply(Command{Kind: CmdRoll, Player: 1, Version: g.Version}); !errors.Is(err, ErrFinished) {
		t.Fatalf("no commands after finish, got %v", err)
	}
}

func TestThreeHomeIsNotAWin(t *testing.T) {
	g := newGame(t, 2, 4)
	g.Players[0].Tokens = [4]int8{53, HomeProgress, HomeProgress, 10}
	do(t, g, CmdRoll, 0, 0)
	do(t, g, CmdMove, 0, 0)
	if g.Phase == Finished {
		t.Fatal("game must continue until all four tokens are home")
	}
}

func TestStaleVersionMakesRetriesIdempotent(t *testing.T) {
	g := newGame(t, 2, 6, 3)
	do(t, g, CmdRoll, 0, 0)
	v := g.Version
	do(t, g, CmdMove, 0, 0)                                                    // applied once
	_, err := g.Apply(Command{Kind: CmdMove, Player: 0, Token: 0, Version: v}) // retry
	if !errors.Is(err, ErrStaleVersion) {
		t.Fatalf("retry with old version must be rejected, got %v", err)
	}
	if g.Players[0].Tokens[0] != 0 {
		t.Fatal("move applied twice")
	}
}

func TestRejectsWrongPlayerAndPhase(t *testing.T) {
	g := newGame(t, 2, 6)
	if _, err := g.Apply(Command{Kind: CmdRoll, Player: 1, Version: g.Version}); !errors.Is(err, ErrNotYourTurn) {
		t.Fatalf("got %v", err)
	}
	if _, err := g.Apply(Command{Kind: CmdMove, Player: 0, Version: g.Version}); !errors.Is(err, ErrWrongPhase) {
		t.Fatalf("got %v", err)
	}
}

func TestTimeoutAutoPlaysAndForfeits(t *testing.T) {
	g := newGame(t, 2, 6, 1)
	for i := 0; i < g.cfg.MaxMissedTurns; i++ {
		g.Turn, g.Phase = 0, AwaitingRoll
		if _, err := g.Apply(Command{Kind: CmdTimeout, Player: 0, Version: g.Version}); err != nil {
			t.Fatal(err)
		}
	}
	if !g.Players[0].Out || g.Phase != Finished || g.Winner != 1 {
		t.Fatalf("3 missed turns forfeit; last player standing wins")
	}
}

func TestTimeLimitPicksLeader(t *testing.T) {
	g := newGame(t, 3, 1)
	g.Players[1].Tokens = [4]int8{20, -1, -1, -1}
	do(t, g, CmdTimeLimit, 0, 0)
	if g.Winner != 1 {
		t.Fatalf("most advanced player wins at the cap, got %d", g.Winner)
	}
}

// FuzzInvariants plays random games and checks invariants that must always hold.
func FuzzInvariants(f *testing.F) {
	f.Add([]byte{6, 3, 6, 6, 2, 5, 1, 4})
	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) == 0 {
			return
		}
		seq := make([]int, len(raw))
		for i, b := range raw {
			seq[i] = int(b%6) + 1
		}
		g, _ := New(DefaultConfig(), []string{"a", "b", "c", "d"}, &FixedDice{Seq: seq})
		for step := 0; step < 5000 && g.Phase != Finished; step++ {
			v := g.Version
			if g.Phase == AwaitingRoll {
				do(t, g, CmdRoll, g.Turn, 0)
			} else {
				legal := g.LegalTokens(g.Rolled)
				do(t, g, CmdMove, g.Turn, legal[int(raw[step%len(raw)])%len(legal)])
			}
			if g.Version != v+1 {
				t.Fatal("version must increase by exactly 1")
			}
			for i, p := range g.Players {
				if g.Home(i) > TokensPerSeat {
					t.Fatal("more than four tokens home")
				}
				for _, tok := range p.Tokens {
					if tok < BaseProgress || tok > HomeProgress {
						t.Fatalf("token out of range: %d", tok)
					}
				}
			}
		}
		// A scripted dice cycle may never finish (e.g. no 6 ever comes up), so
		// termination is covered by TestRandomGamesAlwaysFinish instead.
	})
}

func BenchmarkTurn(b *testing.B) {
	b.ReportAllocs()
	g, _ := New(DefaultConfig(), []string{"a", "b", "c", "d"}, &FixedDice{Seq: []int{6, 3, 5, 2, 6, 1, 4}})
	for i := 0; i < b.N; i++ {
		if g.Phase == Finished {
			g, _ = New(DefaultConfig(), []string{"a", "b", "c", "d"}, &FixedDice{Seq: []int{6, 3, 5, 2, 6, 1, 4}})
		}
		if g.Phase == AwaitingRoll {
			g.Apply(Command{Kind: CmdRoll, Player: g.Turn, Version: g.Version})
		} else {
			g.Apply(Command{Kind: CmdMove, Player: g.Turn, Token: g.LegalTokens(g.Rolled)[0], Version: g.Version})
		}
	}
}

// Random complete games: every game must end with exactly one winner who has
// all four tokens home, and the engine must never reject a legal move.
func TestRandomGamesAlwaysFinish(t *testing.T) {
	for n := 2; n <= 4; n++ {
		for i := 0; i < 200; i++ {
			dice, err := NewSeededDice()
			if err != nil {
				t.Fatal(err)
			}
			ids := []string{"a", "b", "c", "d"}[:n]
			g, _ := New(DefaultConfig(), ids, dice)
			for step := 0; step < 100000 && g.Phase != Finished; step++ {
				if g.Phase == AwaitingRoll {
					do(t, g, CmdRoll, g.Turn, 0)
					continue
				}
				legal := g.LegalTokens(g.Rolled)
				do(t, g, CmdMove, g.Turn, legal[step%len(legal)])
			}
			if g.Phase != Finished || g.Winner < 0 || g.Home(g.Winner) != TokensPerSeat {
				t.Fatalf("%d players, game %d: bad ending phase=%v winner=%d", n, i, g.Phase, g.Winner)
			}
		}
	}
}

func TestLeaveForfeitsAndLastPlayerWins(t *testing.T) {
	g := newGame(t, 3, 1)
	do(t, g, CmdLeave, 0, 0)
	if g.Phase == Finished || g.Turn != 1 {
		t.Fatalf("game continues with two players; turn should pass to seat 1, got turn=%d", g.Turn)
	}
	do(t, g, CmdLeave, 1, 0)
	if g.Phase != Finished || g.Winner != 2 {
		t.Fatalf("last player standing wins, got winner=%d", g.Winner)
	}
}

func TestSafeSquaresProtect(t *testing.T) {
	// A token sitting on its own start square (a safe square) cannot be
	// captured by an opponent landing there.
	g := newGame(t, 2, 3)
	g.Players[0].Tokens = [4]int8{23, -1, -1, -1} // abs 23
	g.Players[1].Tokens = [4]int8{0, -1, -1, -1}  // abs 26, yellow start
	do(t, g, CmdRoll, 0, 0)
	do(t, g, CmdMove, 0, 0) // red lands on abs 26
	if g.Players[1].Tokens[0] != 0 {
		t.Fatal("start squares are safe")
	}
}

func TestWinReasons(t *testing.T) {
	// all four home
	g := newGame(t, 2, 4)
	g.Players[0].Tokens = [4]int8{53, HomeProgress, HomeProgress, HomeProgress}
	do(t, g, CmdRoll, 0, 0)
	do(t, g, CmdMove, 0, 0)
	if g.Reason != ReasonHome {
		t.Fatalf("reason = %q", g.Reason)
	}
	// opponent leaves
	g = newGame(t, 2, 1)
	do(t, g, CmdLeave, 1, 0)
	if g.Winner != 0 || g.Reason != ReasonForfeit {
		t.Fatalf("winner=%d reason=%q", g.Winner, g.Reason)
	}
	// opponent times out repeatedly
	g = newGame(t, 2, 1)
	for g.Phase != Finished {
		g.Turn, g.Phase = 1, AwaitingRoll
		do(t, g, CmdTimeout, 1, 0)
	}
	if g.Winner != 0 || g.Reason != ReasonForfeit {
		t.Fatalf("winner=%d reason=%q", g.Winner, g.Reason)
	}
	// time cap
	g = newGame(t, 2, 1)
	do(t, g, CmdTimeLimit, 0, 0)
	if g.Reason != ReasonTimeLimit {
		t.Fatalf("reason = %q", g.Reason)
	}
}

// Missed-turn counts must be cleared for the player who acted, not for the
// player whose turn it becomes. Regression test.
func TestActingResetsOwnMissedCounter(t *testing.T) {
	g := newGame(t, 2, 6, 3)
	g.Players[0].Missed = 2
	g.Players[1].Missed = 2
	do(t, g, CmdRoll, 0, 0) // 6: token out, still seat 0
	do(t, g, CmdMove, 0, 0)
	do(t, g, CmdRoll, 0, 0) // 3
	do(t, g, CmdMove, 0, 0) // turn passes to seat 1
	if g.Players[0].Missed != 0 {
		t.Fatalf("acting player's counter must reset, got %d", g.Players[0].Missed)
	}
	if g.Players[1].Missed != 2 {
		t.Fatalf("the next player's counter must be untouched, got %d", g.Players[1].Missed)
	}
}

func TestInvalidCommands(t *testing.T) {
	g := newGame(t, 2, 6)
	do(t, g, CmdRoll, 0, 0)
	for name, tc := range map[string]struct {
		cmd  Command
		want error
	}{
		"token out of range":  {Command{Kind: CmdMove, Player: 0, Token: 9, Version: g.Version}, ErrIllegalMove},
		"negative token":      {Command{Kind: CmdMove, Player: 0, Token: -1, Version: g.Version}, ErrIllegalMove},
		"roll while moving":   {Command{Kind: CmdRoll, Player: 0, Version: g.Version}, ErrWrongPhase},
		"bad seat":            {Command{Kind: CmdRoll, Player: 7, Version: g.Version}, ErrBadPlayer},
		"negative seat":       {Command{Kind: CmdRoll, Player: -1, Version: g.Version}, ErrBadPlayer},
		"other player's turn": {Command{Kind: CmdMove, Player: 1, Version: g.Version}, ErrNotYourTurn},
		"stale version":       {Command{Kind: CmdMove, Player: 0, Version: g.Version + 5}, ErrStaleVersion},
	} {
		v := g.Version
		if _, err := g.Apply(tc.cmd); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", name, err, tc.want)
		}
		if g.Version != v {
			t.Errorf("%s: a rejected command must not change the version", name)
		}
	}
	// A yard token cannot move without a 6.
	g = newGame(t, 2, 3)
	g.Players[0].Tokens = [4]int8{5, -1, -1, -1}
	do(t, g, CmdRoll, 0, 0)
	if _, err := g.Apply(Command{Kind: CmdMove, Player: 0, Token: 1, Version: g.Version}); !errors.Is(err, ErrIllegalMove) {
		t.Fatalf("yard token on a 3 must be illegal, got %v", err)
	}
}
