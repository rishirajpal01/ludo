package ws

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/rishirajpal01/ludo/internal/game"
	"github.com/rishirajpal01/ludo/internal/match"
	"github.com/rishirajpal01/ludo/internal/room"
	"github.com/rishirajpal01/ludo/internal/store"
)

// env is a complete server (gateway, matchmaker, rooms) behind httptest.
type env struct {
	t      *testing.T
	srv    *httptest.Server
	gw     *Gateway
	rooms  *room.Manager
	cancel context.CancelFunc
}

// newEnv starts a server. dice == nil uses real random dice; otherwise every
// match replays the scripted sequence.
func newEnv(t *testing.T, turn time.Duration, dice []int) *env {
	return newEnvRate(t, turn, dice, defaultMsgsPerSec)
}

func newEnvRate(t *testing.T, turn time.Duration, dice []int, rate int) *env {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(context.Background())
	results := store.NewWriter(&store.Memory{}, 16, log)
	rooms := room.NewManager(ctx, room.Config{TurnTimeout: turn, MaxDuration: time.Minute, InboxSize: 64},
		game.DefaultConfig(), results, log)
	if dice != nil {
		rooms.NewDice = func() (game.Dice, [32]byte, error) { return &game.FixedDice{Seq: dice}, [32]byte{}, nil }
	}
	mm := match.New(rooms, map[string]int{"2p": 2, "4p": 4}, log)
	go mm.Run(ctx)
	gw := NewGateway(ctx, DevAuth{}, mm, rooms, log)
	gw.msgsPerSec = rate
	e := &env{t: t, srv: httptest.NewServer(gw), gw: gw, rooms: rooms, cancel: cancel}
	t.Cleanup(func() {
		e.srv.Close()
		cancel()
		gw.Wait() // every pump goroutine exited: no leaks
		rooms.Wait(context.Background())
		results.Close()
	})
	return e
}

type client struct {
	t     *testing.T
	conn  *websocket.Conn
	name  string
	room  string
	seat  int
	state map[string]any // latest state message
}

func (e *env) dial(name string) *client {
	e.t.Helper()
	return e.dialWith(name, nil)
}

func (e *env) dialWith(name string, header http.Header) *client {
	e.t.Helper()
	u := "ws" + strings.TrimPrefix(e.srv.URL, "http") + "/?player=" + name
	conn, _, err := websocket.DefaultDialer.Dial(u, header)
	if err != nil {
		e.t.Fatalf("dial %s: %v", name, err)
	}
	c := &client{t: e.t, conn: conn, name: name, seat: -1}
	e.t.Cleanup(func() { conn.Close() })
	return c
}

func (c *client) send(m map[string]any) {
	c.t.Helper()
	if err := c.conn.WriteJSON(m); err != nil {
		c.t.Fatalf("%s send: %v", c.name, err)
	}
}

// until reads messages until pred returns true and returns that message.
func (c *client) until(what string, pred func(m map[string]any) bool) map[string]any {
	c.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c.conn.SetReadDeadline(deadline)
		_, b, err := c.conn.ReadMessage()
		if err != nil {
			c.t.Fatalf("%s: waiting for %s: %v", c.name, what, err)
		}
		var m map[string]any
		json.Unmarshal(b, &m)
		switch m["type"] {
		case "matched":
			c.room, c.seat = m["room"].(string), int(m["seat"].(float64))
		case "state":
			c.state = m
		}
		if pred(m) {
			return m
		}
	}
}

func isType(typ string) func(map[string]any) bool {
	return func(m map[string]any) bool { return m["type"] == typ }
}

func (c *client) expectError(code string) {
	c.t.Helper()
	m := c.until("error "+code, isType("error"))
	if m["code"] != code {
		c.t.Fatalf("%s: got error %v, want %s", c.name, m["code"], code)
	}
}

func (c *client) version() uint64 { return uint64(c.state["v"].(float64)) }
func (c *client) turn() int       { return int(c.state["turn"].(float64)) }

// pair queues two players and waits until both are in a match and have a state.
func (e *env) pair(a, b string) (*client, *client) {
	e.t.Helper()
	ca, cb := e.dial(a), e.dial(b)
	ca.send(map[string]any{"type": "queue", "mode": "2p"})
	cb.send(map[string]any{"type": "queue", "mode": "2p"})
	ca.until("state", isType("state"))
	cb.until("state", isType("state"))
	return ca, cb
}

// whoseTurn returns (mover, other) for the current turn.
func whoseTurn(a, b *client) (*client, *client) {
	if a.turn() == a.seat {
		return a, b
	}
	return b, a
}

func TestQueueMatchRoll(t *testing.T) {
	e := newEnv(t, time.Minute, nil)
	a, b := e.pair("alice", "bob")
	if a.state["phase"] != "awaiting_roll" {
		t.Fatalf("unexpected phase %v", a.state["phase"])
	}
	mover, other := whoseTurn(a, b)
	mover.send(map[string]any{"type": "roll", "room": mover.room, "v": 0})
	other.until("roll applied", func(m map[string]any) bool { return m["type"] == "state" && m["v"].(float64) >= 1 })
	if e.rooms.RoomOf("alice") == "" || e.rooms.RoomOf("bob") == "" {
		t.Fatal("players should be registered as being in a match")
	}
}

func TestErrorCodes(t *testing.T) {
	e := newEnv(t, time.Minute, []int{6, 6, 1})
	a, b := e.pair("alice", "bob")
	mover, other := whoseTurn(a, b)
	room := mover.room

	cases := []struct {
		name string
		who  *client
		msg  any
		code string
	}{
		{"bad json", mover, "{nope", "bad_json"},
		{"unknown type", mover, map[string]any{"type": "dance"}, "unknown_type"},
		{"no such room", mover, map[string]any{"type": "roll", "room": "r_missing", "v": 0}, "no_such_room"},
		{"not your turn", other, map[string]any{"type": "roll", "room": room, "v": 0}, "not_your_turn"},
		{"move before roll", mover, map[string]any{"type": "move", "room": room, "v": 0, "token": 0}, "wrong_phase"},
		{"stale version", mover, map[string]any{"type": "roll", "room": room, "v": 41}, "stale_version"},
	}
	for _, tc := range cases {
		if s, ok := tc.msg.(string); ok {
			tc.who.conn.WriteMessage(websocket.TextMessage, []byte(s))
		} else {
			tc.who.send(tc.msg.(map[string]any))
		}
		tc.who.expectError(tc.code)
	}

	// Roll a 6, then try moves that are not allowed.
	mover.send(map[string]any{"type": "roll", "room": room, "v": mover.version()})
	mover.until("awaiting_move", func(m map[string]any) bool { return m["phase"] == "awaiting_move" })
	mover.send(map[string]any{"type": "roll", "room": room, "v": mover.version()})
	mover.expectError("wrong_phase")
	mover.send(map[string]any{"type": "move", "room": room, "v": mover.version(), "token": 9})
	mover.expectError("illegal_move")
	mover.send(map[string]any{"type": "move", "room": room, "v": mover.version(), "token": -1})
	mover.expectError("illegal_move")
}

func TestStrangerCannotTouchARoom(t *testing.T) {
	e := newEnv(t, time.Minute, nil)
	a, _ := e.pair("alice", "bob")
	m := e.dial("mallory")
	m.send(map[string]any{"type": "roll", "room": a.room, "v": 0})
	m.expectError("not_in_room")
	m.send(map[string]any{"type": "leave", "room": a.room})
	m.expectError("not_in_room")
	if a.state["phase"] != "awaiting_roll" {
		t.Fatal("a stranger must not change the game")
	}
}

func TestQueueRejectsUnknownMode(t *testing.T) {
	e := newEnv(t, time.Minute, nil)
	c := e.dial("alice")
	c.send(map[string]any{"type": "queue", "mode": "9p"})
	c.expectError("queue_unavailable")
	c.send(map[string]any{"type": "queue"})
	c.expectError("queue_unavailable")
}

func TestRateLimit(t *testing.T) {
	e := newEnv(t, time.Minute, nil)
	c := e.dial("alice")
	for i := 0; i < defaultMsgsPerSec+5; i++ {
		c.send(map[string]any{"type": "dance"})
	}
	seen := false
	deadline := time.Now().Add(3 * time.Second)
	for !seen && time.Now().Before(deadline) {
		c.conn.SetReadDeadline(deadline)
		_, b, err := c.conn.ReadMessage()
		if err != nil {
			break
		}
		seen = strings.Contains(string(b), "rate_limited")
	}
	if !seen {
		t.Fatal("flooding must produce rate_limited")
	}
}

func TestOversizedMessageDropsConnection(t *testing.T) {
	e := newEnv(t, time.Minute, nil)
	c := e.dial("alice")
	c.conn.WriteMessage(websocket.TextMessage, []byte(strings.Repeat("x", maxMsgSize+1)))
	c.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		if _, _, err := c.conn.ReadMessage(); err != nil {
			return // closed, as expected
		}
	}
}

func TestLeaveGivesOpponentTheWinByForfeit(t *testing.T) {
	e := newEnv(t, time.Minute, nil)
	a, b := e.pair("alice", "bob")
	b.send(map[string]any{"type": "leave", "room": b.room})
	m := a.until("finished", func(m map[string]any) bool { return m["phase"] == "finished" })
	if int(m["winner"].(float64)) != a.seat || m["reason"] != "forfeit" {
		t.Fatalf("winner=%v reason=%v", m["winner"], m["reason"])
	}
	// The finished room is gone, so late commands get a clear answer.
	for i := 0; e.rooms.Len() != 0 && i < 100; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	a.send(map[string]any{"type": "roll", "room": a.room, "v": 0})
	a.expectError("no_such_room")
	if e.rooms.RoomOf("alice") != "" {
		t.Fatal("players must be released when their match ends")
	}
}

func TestInactivityForfeitsAndOpponentWins(t *testing.T) {
	e := newEnv(t, 20*time.Millisecond, []int{2})
	a, b := e.pair("alice", "bob")
	// Alice acts every turn she gets; bob never does.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		a.conn.SetReadDeadline(deadline)
		_, raw, err := a.conn.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		json.Unmarshal(raw, &m)
		if m["type"] != "state" {
			continue
		}
		if m["phase"] == "finished" {
			if m["reason"] != "forfeit" || int(m["winner"].(float64)) == b.seat {
				t.Fatalf("expected a forfeit win for alice, got %v", m)
			}
			players := m["players"].([]any)
			if players[b.seat].(map[string]any)["out"] != true {
				t.Fatal("bob should be marked out")
			}
			return
		}
		if int(m["turn"].(float64)) == a.seat && m["phase"] == "awaiting_roll" {
			a.send(map[string]any{"type": "roll", "room": a.room, "v": m["v"]})
		}
	}
	t.Fatal("game did not end by forfeit")
}

func TestReconnectResumesTheSameSeat(t *testing.T) {
	e := newEnv(t, time.Minute, nil)
	a, b := e.pair("alice", "bob")
	room, seat := a.room, a.seat
	a.conn.Close() // network drop

	// Resume with the room id (what the page does after a refresh).
	a2 := e.dial("alice")
	a2.send(map[string]any{"type": "resume", "room": room})
	a2.until("matched", isType("matched"))
	a2.until("state", isType("state"))
	if a2.seat != seat || a2.room != room {
		t.Fatalf("resume must restore seat %d in %s, got %d in %s", seat, room, a2.seat, a2.room)
	}
	// The match carries on: whoever's turn it is rolls and the other side sees it.
	mover, other := whoseTurn(a2, b)
	mover.send(map[string]any{"type": "roll", "room": mover.room, "v": mover.version()})
	other.until("roll applied", func(m map[string]any) bool { return m["type"] == "state" && m["v"].(float64) >= 1 })
}

func TestQueueWhileInMatchRejoinsIt(t *testing.T) {
	e := newEnv(t, time.Minute, nil)
	a, _ := e.pair("alice", "bob")
	room := a.room
	a.conn.Close() // closed the tab; sessionStorage (and the room id) is gone

	a2 := e.dial("alice")
	a2.send(map[string]any{"type": "queue", "mode": "2p"})
	m := a2.until("matched", isType("matched"))
	if m["room"] != room {
		t.Fatalf("queueing while in a match must rejoin it, got room %v", m["room"])
	}
	a2.until("state", isType("state"))
}

func TestDuplicateNameInQueueIsRejected(t *testing.T) {
	e := newEnv(t, time.Minute, nil)
	first, second := e.dial("sam"), e.dial("sam")
	first.send(map[string]any{"type": "queue", "mode": "2p"})
	time.Sleep(50 * time.Millisecond)
	second.send(map[string]any{"type": "queue", "mode": "2p"})
	second.expectError("name_taken")
}

func TestCancelLeavesTheQueue(t *testing.T) {
	e := newEnv(t, time.Minute, nil)
	a, b := e.dial("alice"), e.dial("bob")
	a.send(map[string]any{"type": "queue", "mode": "2p"})
	a.send(map[string]any{"type": "cancel"})
	time.Sleep(50 * time.Millisecond)
	b.send(map[string]any{"type": "queue", "mode": "2p"})
	time.Sleep(100 * time.Millisecond)
	if e.rooms.Len() != 0 {
		t.Fatal("a cancelled player must not be matched")
	}
}

// Two bots play a full match over real WebSockets with random dice. It must
// end with a winner who has all four tokens home.
func TestFullGameOverWebSocket(t *testing.T) {
	e := newEnvRate(t, time.Minute, nil, 100000) // bots play faster than any human
	a, b := e.pair("alice", "bob")
	done := make(chan map[string]any, 2)
	// act reacts to one state message; it returns true when the game is over.
	act := func(c *client, m map[string]any) bool {
		switch m["phase"] {
		case "finished":
			done <- m
			return true
		case "awaiting_roll":
			if int(m["turn"].(float64)) == c.seat {
				c.conn.WriteJSON(map[string]any{"type": "roll", "room": c.room, "v": m["v"]})
			}
		case "awaiting_move":
			if int(m["turn"].(float64)) == c.seat {
				legal := m["legal"].([]any)
				c.conn.WriteJSON(map[string]any{"type": "move", "room": c.room, "v": m["v"], "token": legal[len(legal)-1]})
			}
		}
		return false
	}
	play := func(c *client) { // one goroutine per client: it is the only writer
		if act(c, c.state) { // the state pair() already consumed
			return
		}
		for {
			c.conn.SetReadDeadline(time.Now().Add(20 * time.Second))
			_, raw, err := c.conn.ReadMessage()
			if err != nil {
				done <- map[string]any{"error": err.Error()}
				return
			}
			var m map[string]any
			json.Unmarshal(raw, &m)
			if m["type"] == "state" && act(c, m) {
				return
			}
		}
	}
	go play(a)
	go play(b)

	for i := 0; i < 2; i++ {
		m := <-done
		if m["error"] != nil {
			t.Fatalf("client failed: %v", m["error"])
		}
		winner := m["players"].([]any)[int(m["winner"].(float64))].(map[string]any)
		if m["reason"] != "home" || int(winner["home"].(float64)) != 4 {
			t.Fatalf("expected a normal win with 4 tokens home, got reason=%v winner=%v", m["reason"], winner)
		}
	}
}

func TestOriginPolicy(t *testing.T) {
	req := func(origin, host string) *http.Request {
		r := httptest.NewRequest("GET", "http://"+host+"/ws", nil)
		r.Host = host
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		return r
	}
	allow := originPolicy([]string{"play.example.com"})
	for _, tc := range []struct {
		origin, host string
		want         bool
	}{
		{"", "localhost:8080", true},                          // CLI client
		{"http://localhost:8080", "localhost:8080", true},     // same origin
		{"https://play.example.com", "10.0.0.5:8080", true},   // behind a proxy, allow-listed
		{"https://evil.example.org", "localhost:8080", false}, // cross-site
		{"https://PLAY.example.com", "10.0.0.5:8080", true},   // case-insensitive
		{"::bad::", "localhost:8080", false},                  // malformed
	} {
		if got := allow(req(tc.origin, tc.host)); got != tc.want {
			t.Errorf("origin %q host %q: got %v want %v", tc.origin, tc.host, got, tc.want)
		}
	}
	if !originPolicy([]string{"*"})(req("https://anything.test", "localhost")) {
		t.Error("* must allow any origin")
	}
}
