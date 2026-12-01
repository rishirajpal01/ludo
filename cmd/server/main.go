// Command server is the composition root: every dependency is built and
// wired here by hand. No DI framework: the compiler checks the graph.
package main

import (
	"context"
	"errors"
	"expvar"
	"flag"
	"log/slog"
	"net"
	"net/http"
	_ "net/http/pprof" // registers /debug/pprof on DefaultServeMux, served only on the admin port
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/rishirajpal01/ludo/internal/config"
	"github.com/rishirajpal01/ludo/internal/match"
	"github.com/rishirajpal01/ludo/internal/openurl"
	"github.com/rishirajpal01/ludo/internal/room"
	"github.com/rishirajpal01/ludo/internal/store"
	"github.com/rishirajpal01/ludo/internal/ws"
	"github.com/rishirajpal01/ludo/web"
)

func main() {
	cfg, err := config.FromOS(os.Args[1:])
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		os.Exit(2)
	}
	if err := run(cfg); err != nil {
		slog.Error("server failed", "err", err)
		os.Exit(1)
	}
}

func run(cfg config.Config) error {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))

	// Separate lifetimes: a signal stops new work immediately, but rooms and
	// connections get their own contexts so matches can drain.
	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	roomsCtx, cancelRooms := context.WithCancel(context.Background())
	defer cancelRooms()
	connsCtx, cancelConns := context.WithCancel(context.Background())
	defer cancelConns()

	results := store.NewWriter(&store.Memory{}, 1024, log) // swap in Postgres here
	rooms := room.NewManager(roomsCtx, room.Config{
		TurnTimeout: cfg.TurnTimeout + 500*time.Millisecond, // grace for network latency
		MaxDuration: cfg.MatchTimeout,
		InboxSize:   64,
	}, cfg.Rules, results, log)
	mm := match.New(rooms, map[string]int{"2p": 2, "3p": 3, "4p": 4}, log)
	gw := ws.NewGateway(connsCtx, ws.DevAuth{}, mm, rooms, log)

	gw.AllowOrigins(cfg.AllowedOrigins)

	go mm.Run(sigCtx) // stops taking new matches the moment a signal arrives

	var ready atomic.Bool
	ready.Store(true)
	mux := http.NewServeMux()
	mux.Handle("/ws", gw)
	mux.Handle("/", http.FileServerFS(web.FS))
	mux.HandleFunc("/healthz", func(http.ResponseWriter, *http.Request) {}) // process is alive
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !ready.Load() {
			http.Error(w, "draining", http.StatusServiceUnavailable)
		}
	})
	expvar.Publish("active_rooms", expvar.Func(func() any { return rooms.Len() }))

	srv := &http.Server{Addr: cfg.Addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	var admin *http.Server
	if cfg.AdminAddr != "" {
		admin = &http.Server{Addr: cfg.AdminAddr, Handler: http.DefaultServeMux, ReadHeaderTimeout: 5 * time.Second}
		go func() {
			if err := admin.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("admin listen", "err", err)
			}
		}()
	}

	ln, err := net.Listen("tcp", cfg.Addr) // bind first so a busy port fails fast
	if err != nil {
		return err
	}
	serveErr := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()
	url := localURL(ln.Addr())
	log.Info("listening", "addr", cfg.Addr, "admin", cfg.AdminAddr, "url", url)
	if cfg.OpenBrowser {
		go openPlayerTabs(url, log)
	}

	select {
	case err := <-serveErr:
		return err
	case <-sigCtx.Done():
	}
	stop() // restore default signal handling: a second Ctrl-C kills the process
	log.Info("shutting down: draining matches", "active_rooms", rooms.Len())
	ready.Store(false) // load balancer stops sending new players here

	// 1. Let in-flight matches finish, bounded by the drain deadline.
	drainCtx, cancelDrain := context.WithTimeout(context.Background(), cfg.DrainTimeout)
	if err := rooms.Wait(drainCtx); err != nil {
		log.Warn("drain deadline hit, abandoning matches", "active_rooms", rooms.Len())
	}
	cancelDrain()
	cancelRooms()
	rooms.Wait(context.Background()) // every room goroutine has exited now

	// 2. Close listeners. Shutdown does NOT close hijacked WebSocket conns...
	shutCtx, cancelShut := context.WithTimeout(context.Background(), 5*time.Second)
	srv.Shutdown(shutCtx)
	if admin != nil {
		admin.Shutdown(shutCtx)
	}
	cancelShut()
	// ...so cancel every client context ourselves and wait for the pumps.
	cancelConns()
	gw.Wait()

	// 3. Rooms (the only senders) are gone, so closing the result queue is safe.
	results.Close()
	log.Info("bye")
	return nil
}

// localURL turns a listener address into a URL that works in a local browser.
func localURL(a net.Addr) string {
	_, port, _ := net.SplitHostPort(a.String())
	return "http://localhost:" + port
}

// openPlayerTabs opens two tabs so one person can play both seats. The tab
// parameter only pre-fills a distinct default name in each tab.
func openPlayerTabs(url string, log *slog.Logger) {
	for i := 1; i <= 2; i++ {
		if err := openurl.Open(url + "/?tab=" + string(rune('0'+i))); err != nil {
			log.Warn("could not open a browser, open these URLs yourself",
				"err", err, "player1", url+"/?tab=1", "player2", url+"/?tab=2")
			return
		}
		time.Sleep(400 * time.Millisecond) // let the first tab register before the second
	}
}
