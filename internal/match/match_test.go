package match

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rishirajpal01/ludo/internal/room"
)

type fakeSender struct {
	mu   sync.Mutex
	msgs []string
}

func (f *fakeSender) Send(b []byte) bool {
	f.mu.Lock()
	f.msgs = append(f.msgs, string(b))
	f.mu.Unlock()
	return true
}
func (f *fakeSender) Close() {}
func (f *fakeSender) last() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.msgs) == 0 {
		return ""
	}
	return f.msgs[len(f.msgs)-1]
}

type fakeCreator struct {
	mu    sync.Mutex
	rooms [][]room.Seat
}

func (f *fakeCreator) CreateRoom(seats []room.Seat) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rooms = append(f.rooms, seats)
	return "r", nil
}

func (f *fakeCreator) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.rooms)
}

func start(t *testing.T) (*Matchmaker, *fakeCreator) {
	t.Helper()
	fc := &fakeCreator{}
	m := New(fc, map[string]int{"2p": 2}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go m.Run(ctx)
	return m, fc
}

func waitCount(t *testing.T, fc *fakeCreator, want int) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if fc.count() == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("rooms = %d, want %d", fc.count(), want)
}

func TestTwoPlayersMakeARoom(t *testing.T) {
	m, fc := start(t)
	m.Join("2p", room.Seat{PlayerID: "a"})
	m.Join("2p", room.Seat{PlayerID: "b"})
	waitCount(t, fc, 1)
}

func TestUnknownModeRejected(t *testing.T) {
	m, _ := start(t)
	if m.Join("9p", room.Seat{PlayerID: "a"}) {
		t.Fatal("unknown mode must be rejected")
	}
}

func TestRequeueDoesNotMatchYourself(t *testing.T) {
	m, fc := start(t)
	a := &fakeSender{}
	m.Join("2p", room.Seat{PlayerID: "a", Sender: a})
	m.Join("2p", room.Seat{PlayerID: "a", Sender: a})
	time.Sleep(50 * time.Millisecond)
	if fc.count() != 0 {
		t.Fatal("a player must never be matched against themselves")
	}
}

func TestLeftPlayerIsNeverMatched(t *testing.T) {
	m, fc := start(t)
	ghost := &fakeSender{}
	m.Join("2p", room.Seat{PlayerID: "ghost", Sender: ghost})
	m.Leave("ghost", ghost)
	m.Join("2p", room.Seat{PlayerID: "b"})
	time.Sleep(50 * time.Millisecond)
	if fc.count() != 0 {
		t.Fatal("a disconnected player must not be matched")
	}
	m.Join("2p", room.Seat{PlayerID: "c"})
	waitCount(t, fc, 1)
}

func TestSecondConnectionWithSameNameIsRejected(t *testing.T) {
	m, fc := start(t)
	first, second := &fakeSender{}, &fakeSender{}
	m.Join("2p", room.Seat{PlayerID: "sam", Sender: first})
	m.Join("2p", room.Seat{PlayerID: "sam", Sender: second})
	for i := 0; i < 200 && second.last() == ""; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if !strings.Contains(second.last(), "name_taken") {
		t.Fatalf("second connection should get name_taken, got %q", second.last())
	}
	if first.last() != "" || fc.count() != 0 {
		t.Fatal("the first entry must be untouched and no match made")
	}
}

// A stale connection closing late must not remove the entry of the newer
// connection that took over the same name.
func TestLateLeaveFromOldConnectionKeepsNewEntry(t *testing.T) {
	m, fc := start(t)
	old, fresh := &fakeSender{}, &fakeSender{}
	m.Join("2p", room.Seat{PlayerID: "sam", Sender: old})
	m.Leave("sam", old)
	m.Join("2p", room.Seat{PlayerID: "sam", Sender: fresh})
	m.Leave("sam", old) // duplicate/late close of the old socket
	m.Join("2p", room.Seat{PlayerID: "kim"})
	waitCount(t, fc, 1)
}

func TestRequeueInAnotherModeMovesTheEntry(t *testing.T) {
	fc := &fakeCreator{}
	m := New(fc, map[string]int{"2p": 2, "3p": 3}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go m.Run(ctx)
	a := &fakeSender{}
	m.Join("2p", room.Seat{PlayerID: "a", Sender: a})
	m.Join("3p", room.Seat{PlayerID: "a", Sender: a})
	m.Join("2p", room.Seat{PlayerID: "b"})
	time.Sleep(50 * time.Millisecond)
	if fc.count() != 0 {
		t.Fatal("a must only be queued for the last mode it asked for")
	}
}
