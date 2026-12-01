package room

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"sync"

	"github.com/rishirajpal01/ludo/internal/game"
)

// Manager is the room registry. A plain map + RWMutex: it's a small shared
// structure with no I/O under the lock, which is exactly what a mutex is for.
type Manager struct {
	mu       sync.RWMutex
	rooms    map[string]*Room
	byPlayer map[string]string // player id -> id of the room they are playing in
	wg       sync.WaitGroup    // tracks room goroutines for graceful drain

	ctx  context.Context // parent for every room goroutine
	cfg  Config
	gcfg game.Config
	sink ResultSink
	log  *slog.Logger

	// NewDice builds a match's dice and returns its audit seed. Tests replace
	// it with scripted dice; production keeps the default.
	NewDice func() (game.Dice, [32]byte, error)
}

func NewManager(ctx context.Context, cfg Config, gcfg game.Config, sink ResultSink, log *slog.Logger) *Manager {
	return &Manager{rooms: make(map[string]*Room), byPlayer: make(map[string]string), ctx: ctx, cfg: cfg, gcfg: gcfg, sink: sink, log: log,
		NewDice: func() (game.Dice, [32]byte, error) {
			d, err := game.NewSeededDice()
			if err != nil {
				return nil, [32]byte{}, err
			}
			return d, d.Seed, nil
		}}
}

// CreateRoom satisfies match.RoomCreator. It starts the room goroutine and
// guarantees the registry entry is removed when that goroutine exits.
func (m *Manager) CreateRoom(seats []Seat) (string, error) {
	dice, seed, err := m.NewDice()
	if err != nil {
		return "", err
	}
	id := newID()
	r, err := New(id, m.cfg, m.gcfg, seats, dice, seed, m.sink, m.log)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	m.rooms[id] = r
	for _, p := range r.Players() {
		m.byPlayer[p] = id
	}
	m.mu.Unlock()

	m.wg.Add(1) // Add before go, never inside the goroutine
	go func() {
		defer m.wg.Done()
		defer m.remove(id) // runs even after a recovered panic: no stale entries
		r.Run(m.ctx)
	}()
	return id, nil
}

func (m *Manager) Get(id string) *Room {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.rooms[id]
}

// RoomOf returns the room the player is currently playing in, or "".
func (m *Manager) RoomOf(playerID string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.byPlayer[playerID]
}

func (m *Manager) Len() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.rooms)
}

func (m *Manager) remove(id string) {
	m.mu.Lock()
	if r := m.rooms[id]; r != nil {
		for _, p := range r.Players() {
			if m.byPlayer[p] == id {
				delete(m.byPlayer, p)
			}
		}
	}
	delete(m.rooms, id)
	m.mu.Unlock()
}

// Wait blocks until every room goroutine has exited or ctx ends.
func (m *Manager) Wait(ctx context.Context) error {
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err() // the helper goroutine exits once rooms are cancelled
	}
}

func newID() string {
	var b [8]byte
	rand.Read(b[:])
	return "r_" + hex.EncodeToString(b[:])
}
