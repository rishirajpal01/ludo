// Package store persists match results off the hot path.
package store

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/rishirajpal01/ludo/internal/room"
)

// ResultStore is the persistence port. Postgres in prod, Memory in tests.
type ResultStore interface {
	SaveResult(ctx context.Context, r room.Result) error
}

type Memory struct {
	mu      sync.Mutex
	results []room.Result
}

func (m *Memory) SaveResult(_ context.Context, r room.Result) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.results = append(m.results, r)
	return nil
}

func (m *Memory) Results() []room.Result {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]room.Result(nil), m.results...) // copy: callers can't alias our slice
}

// Writer is a bounded queue + one goroutine. It satisfies room.ResultSink.
// Rooms hand off results without ever waiting on the database.
type Writer struct {
	q     chan room.Result
	store ResultStore
	log   *slog.Logger
	done  chan struct{}
}

func NewWriter(s ResultStore, size int, log *slog.Logger) *Writer {
	w := &Writer{q: make(chan room.Result, size), store: s, log: log, done: make(chan struct{})}
	go w.loop()
	return w
}

// Submit never blocks. A full queue means the DB is badly behind: drop,
// log and alert rather than freeze every room.
func (w *Writer) Submit(r room.Result) {
	select {
	case w.q <- r:
	default:
		w.log.Error("result queue full, dropping result", "room", r.RoomID)
	}
}

func (w *Writer) loop() {
	defer close(w.done)
	for r := range w.q { // exits when Close closes the channel
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := w.store.SaveResult(ctx, r); err != nil {
			w.log.Error("save result", "room", r.RoomID, "err", err)
		}
		cancel() // always cancel: a leaked timer-context per result adds up
	}
}

// Close flushes queued results. Call it only after every room has exited:
// rooms are the senders, and only the sender side may close a channel.
func (w *Writer) Close() {
	close(w.q)
	<-w.done
}
