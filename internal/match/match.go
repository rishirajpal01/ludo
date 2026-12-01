// Package match is a FIFO matchmaker. One goroutine owns all queues, so
// joins and leaves need no locks.
package match

import (
	"context"
	"log/slog"

	"github.com/rishirajpal01/ludo/internal/proto"
	"github.com/rishirajpal01/ludo/internal/room"
)

// RoomCreator is the only thing the matchmaker needs from the room layer.
type RoomCreator interface {
	CreateRoom(seats []room.Seat) (string, error)
}

// event is a join (mode set) or a leave (mode empty). Both travel on one
// channel so the matchmaker sees them in the order they happened: a player
// who leaves can never be matched by a join that came after.
type event struct {
	mode string
	seat room.Seat // for a leave, only PlayerID is set
}

type Matchmaker struct {
	sizes   map[string]int // mode -> players per match
	creator RoomCreator
	events  chan event
	log     *slog.Logger
}

func New(creator RoomCreator, sizes map[string]int, log *slog.Logger) *Matchmaker {
	return &Matchmaker{sizes: sizes, creator: creator, events: make(chan event, 512), log: log}
}

// Join is non-blocking; false means unknown mode or the matchmaker is overloaded.
func (m *Matchmaker) Join(mode string, s room.Seat) bool {
	if _, ok := m.sizes[mode]; !ok {
		return false
	}
	select {
	case m.events <- event{mode: mode, seat: s}:
		return true
	default:
		return false
	}
}

// Leave removes a player's queue entry so we never match a ghost. The sender
// is part of the key: a stale connection closing late must not remove the
// entry of a newer connection with the same player id.
func (m *Matchmaker) Leave(playerID string, s room.Sender) {
	select {
	case m.events <- event{seat: room.Seat{PlayerID: playerID, Sender: s}}:
	default:
	}
}

func (m *Matchmaker) Run(ctx context.Context) {
	queues := make(map[string][]room.Seat, len(m.sizes))
	for {
		select {
		case j := <-m.events:
			if j.mode == "" { // leave
				for mode, q := range queues {
					queues[mode] = removePlayer(q, j.seat.PlayerID, j.seat.Sender)
				}
				continue
			}
			if taken(queues, j.seat) {
				if j.seat.Sender != nil {
					j.seat.Sender.Send(proto.EncodeError("name_taken", 0))
				}
				continue
			}
			for mode, q := range queues { // re-queuing from the same connection replaces its old entry
				queues[mode] = removePlayer(q, j.seat.PlayerID, j.seat.Sender)
			}
			q := append(queues[j.mode], j.seat)
			if n := m.sizes[j.mode]; len(q) >= n {
				// Copy the matched seats out: q[:n] would alias the queue's
				// backing array, and the next append would overwrite them.
				seats := append([]room.Seat(nil), q[:n]...)
				rest := copy(q, q[n:])
				clear(q[rest:]) // drop stale references in the tail
				q = q[:rest]
				if _, err := m.creator.CreateRoom(seats); err != nil {
					m.log.Error("create room", "err", err)
				}
			}
			queues[j.mode] = q
			// TODO(v2): bot backfill after a wait threshold.
		case <-ctx.Done():
			return
		}
	}
}

// taken reports whether another connection is already queued under the same
// player id (in any mode). Two people must not share a name.
func taken(queues map[string][]room.Seat, seat room.Seat) bool {
	for _, q := range queues {
		for _, s := range q {
			if s.PlayerID == seat.PlayerID && s.Sender != seat.Sender {
				return true
			}
		}
	}
	return false
}

// removePlayer drops the player's entries made by sender s.
func removePlayer(q []room.Seat, id string, s room.Sender) []room.Seat {
	out := q[:0]
	for _, x := range q {
		if !(x.PlayerID == id && x.Sender == s) {
			out = append(out, x)
		}
	}
	clear(q[len(out):]) // drop references so removed senders can be collected
	return out
}
