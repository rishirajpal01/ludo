package room

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/rishirajpal01/ludo/internal/game"
)

// fakeSender records messages. Safe for concurrent use because the room
// goroutine writes and the test goroutine reads.
type fakeSender struct {
	mu   sync.Mutex
	msgs [][]byte
}

func (f *fakeSender) Send(b []byte) bool {
	f.mu.Lock()
	f.msgs = append(f.msgs, b)
	f.mu.Unlock()
	return true
}
func (f *fakeSender) Close() {}

// version returns the version in the latest state message, or -1 if none yet.
func (f *fakeSender) version() float64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.msgs) - 1; i >= 0; i-- {
		var m map[string]any
		json.Unmarshal(f.msgs[i], &m)
		if m["type"] == "state" {
			return m["v"].(float64)
		}
	}
	return -1
}

type sinkFunc func(Result)

func (f sinkFunc) Submit(r Result) { f(r) }

func newTestRoom(t *testing.T, turn time.Duration, dice []int, sink ResultSink) (*Room, []*fakeSender) {
	t.Helper()
	a, b := &fakeSender{}, &fakeSender{}
	r, err := New("r1", Config{TurnTimeout: turn, MaxDuration: time.Minute, InboxSize: 64}, game.DefaultConfig(),
		[]Seat{{"a", a}, {"b", b}}, &game.FixedDice{Seq: dice}, [32]byte{}, sink,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return r, []*fakeSender{a, b}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Many goroutines race to roll at the same version: exactly one must apply.
func TestConcurrentDuplicateRollsApplyOnce(t *testing.T) {
	r, s := newTestRoom(t, time.Minute, []int{6}, sinkFunc(func(Result) {}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Run(ctx)

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.Submit(Inbound{PlayerID: "a", Sender: s[0], Cmd: game.Command{Kind: game.CmdRoll, Version: 0}})
		}()
	}
	wg.Wait()
	waitFor(t, func() bool { return s[1].version() >= 1 })
	time.Sleep(20 * time.Millisecond) // let the rest of the duplicates be rejected
	if v := s[1].version(); v != 1 {
		t.Fatalf("20 duplicate rolls must apply exactly once, version=%v", v)
	}
}

// Nobody plays: timeouts auto-play, then 3 missed turns forfeit, and the
// room goroutine exits and reports a result.
func TestTimeoutsForfeitAndRoomExits(t *testing.T) {
	got := make(chan Result, 1)
	r, _ := newTestRoom(t, 10*time.Millisecond, []int{2}, sinkFunc(func(res Result) { got <- res }))
	before := runtime.NumGoroutine()
	done := make(chan struct{})
	go func() { r.Run(context.Background()); close(done) }()

	select {
	case res := <-got:
		if res.Winner == "" {
			t.Fatal("expected a winner after forfeits")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("room never finished")
	}
	<-done
	waitFor(t, func() bool { return runtime.NumGoroutine() <= before })
}

// A player not seated in the room is rejected.
func TestStrangerRejected(t *testing.T) {
	r, _ := newTestRoom(t, time.Minute, []int{6}, sinkFunc(func(Result) {}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Run(ctx)
	x := &fakeSender{}
	r.Submit(Inbound{PlayerID: "mallory", Sender: x, Cmd: game.Command{Kind: game.CmdRoll}})
	waitFor(t, func() bool { x.mu.Lock(); defer x.mu.Unlock(); return len(x.msgs) == 1 })
}
