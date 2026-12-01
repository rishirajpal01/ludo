// Package ws is the WebSocket gateway: auth on upgrade, one read pump and
// one write pump per connection, and a router from message types to the
// matchmaker or a room.
package ws

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/rishirajpal01/ludo/internal/game"
	"github.com/rishirajpal01/ludo/internal/proto"
	"github.com/rishirajpal01/ludo/internal/room"
)

const (
	writeWait         = 5 * time.Second
	pongWait          = 30 * time.Second
	pingPeriod        = 25 * time.Second // must be < pongWait
	maxMsgSize        = 1024             // commands are tiny; reject anything bigger
	sendBuffer        = 32               // ~10 actions behind = dead or nearly dead
	defaultMsgsPerSec = 10               // simple per-connection rate limit
)

// Authenticator turns a request into a player id. Prod verifies a JWT;
// DevAuth trusts the ?player= query parameter. It is for local play and
// demos only: anyone can claim any name.
type Authenticator interface {
	Authenticate(r *http.Request) (string, error)
}

type DevAuth struct{}

func (DevAuth) Authenticate(r *http.Request) (string, error) {
	if id := r.URL.Query().Get("player"); id != "" {
		return id, nil
	}
	return "", errors.New("missing player")
}

// Matchmaker and Rooms are the gateway's view of its dependencies.
type Matchmaker interface {
	Join(mode string, s room.Seat) bool
	Leave(playerID string, s room.Sender)
}

type Rooms interface {
	Get(id string) *room.Room
	RoomOf(playerID string) string // room the player is already playing in, or ""
}

type Gateway struct {
	auth     Authenticator
	mm       Matchmaker
	rooms    Rooms
	log      *slog.Logger
	upgrader websocket.Upgrader

	msgsPerSec int // per-connection rate limit

	ctx context.Context // parent of every client ctx; cancel it to drop all connections
	wg  sync.WaitGroup  // tracks pump goroutines for shutdown
}

func NewGateway(ctx context.Context, auth Authenticator, mm Matchmaker, rooms Rooms, log *slog.Logger) *Gateway {
	return &Gateway{auth: auth, mm: mm, rooms: rooms, log: log, ctx: ctx, msgsPerSec: defaultMsgsPerSec,
		upgrader: websocket.Upgrader{
			ReadBufferSize:  1024,
			WriteBufferSize: 1024,
			// Share write buffers between idle connections: most Ludo
			// connections are idle most of the time.
			WriteBufferPool:   &sync.Pool{},
			EnableCompression: false, // ~400 B messages barely compress; deflate state costs memory
			// CheckOrigin is left nil: browsers must connect from the same origin
			// as the page, while clients that send no Origin header (CLI tools,
			// bots, tests) are allowed.
		}}
}

// AllowOrigins sets which browser origins may open a WebSocket. By default only
// the page's own origin may. Entries are hosts such as "play.example.com";
// "*" allows any origin. Requests without an Origin header (CLI tools) are
// always allowed. Use this when a proxy or CDN sits in front of the server.
func (g *Gateway) AllowOrigins(hosts []string) {
	g.upgrader.CheckOrigin = originPolicy(hosts)
}

func originPolicy(hosts []string) func(*http.Request) bool {
	return func(r *http.Request) bool {
		origin := r.Header.Get("Origin")
		if origin == "" {
			return true
		}
		u, err := url.Parse(origin)
		if err != nil {
			return false
		}
		if strings.EqualFold(u.Host, r.Host) {
			return true
		}
		for _, h := range hosts {
			if h == "*" || strings.EqualFold(h, u.Host) {
				return true
			}
		}
		return false
	}
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	playerID, err := g.auth.Authenticate(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	conn, err := g.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return // Upgrade already wrote the HTTP error
	}
	ctx, cancel := context.WithCancel(g.ctx)
	c := &Client{id: playerID, conn: conn, send: make(chan []byte, sendBuffer), ctx: ctx, cancel: cancel}
	g.wg.Add(2)
	go func() { defer g.wg.Done(); c.writePump() }()
	go func() { defer g.wg.Done(); g.readPump(c) }()
}

// Wait blocks until every pump goroutine has exited. http.Server.Shutdown
// does not track hijacked (upgraded) connections, so we must.
func (g *Gateway) Wait() { g.wg.Wait() }

// Client is one connection. It satisfies room.Sender.
type Client struct {
	id     string
	conn   *websocket.Conn
	send   chan []byte // never closed: we cancel ctx instead, so "send on closed channel" can't happen
	ctx    context.Context
	cancel context.CancelFunc
	once   sync.Once
}

// Send never blocks. If the buffer is full the client is too slow: kick it.
// It will reconnect and get a fresh snapshot, so nothing is lost.
func (c *Client) Send(msg []byte) bool {
	if c.ctx.Err() != nil {
		return false
	}
	select {
	case c.send <- msg:
		return true
	default:
		c.Close()
		return false
	}
}

// Close is idempotent and safe from any goroutine (room, read pump, write pump).
func (c *Client) Close() {
	c.once.Do(func() {
		c.cancel()
		c.conn.Close() // unblocks ReadMessage in the read pump
	})
}

// readPump is the ONLY goroutine that reads from conn.
func (g *Gateway) readPump(c *Client) {
	defer func() {
		c.Close()
		g.mm.Leave(c.id, c) // never match a ghost
	}()
	c.conn.SetReadLimit(maxMsgSize)
	c.conn.SetReadDeadline(time.Now().Add(pongWait))
	c.conn.SetPongHandler(func(string) error {
		return c.conn.SetReadDeadline(time.Now().Add(pongWait))
	})
	windowStart, count := time.Now(), 0
	for {
		_, data, err := c.conn.ReadMessage() // deadline exceeded = dead peer
		if err != nil {
			return
		}
		if now := time.Now(); now.Sub(windowStart) >= time.Second {
			windowStart, count = now, 0
		}
		if count++; count > g.msgsPerSec {
			c.Send(proto.EncodeError("rate_limited", 0))
			continue
		}
		g.route(c, data)
	}
}

// route dispatches one message. It must never block for long, or the read
// pump stops answering pings and looks dead.
func (g *Gateway) route(c *Client, data []byte) {
	var in proto.In
	if err := json.Unmarshal(data, &in); err != nil {
		c.Send(proto.EncodeError("bad_json", 0))
		return
	}
	switch in.Type {
	case "queue":
		// Already playing (for example the tab was closed and reopened)?
		// Put them back in that match instead of starting a second one.
		if rid := g.rooms.RoomOf(c.id); rid != "" {
			if r := g.rooms.Get(rid); r != nil && r.Submit(room.Inbound{Kind: room.InAttach, PlayerID: c.id, Sender: c}) {
				return
			}
		}
		if !g.mm.Join(in.Mode, room.Seat{PlayerID: c.id, Sender: c}) {
			c.Send(proto.EncodeError("queue_unavailable", 0))
		}
	case "cancel": // stop waiting in the queue
		g.mm.Leave(c.id, c)
	case "roll", "move", "resume", "leave":
		r := g.rooms.Get(in.Room)
		if r == nil {
			c.Send(proto.EncodeError("no_such_room", 0))
			return
		}
		msg := room.Inbound{PlayerID: c.id, Sender: c}
		switch in.Type {
		case "roll":
			msg.Cmd = game.Command{Kind: game.CmdRoll, Version: in.V}
		case "move":
			msg.Cmd = game.Command{Kind: game.CmdMove, Token: in.Token, Version: in.V}
		case "resume":
			msg.Kind = room.InAttach
		case "leave":
			msg.Kind = room.InLeave
		}
		if !r.Submit(msg) {
			c.Send(proto.EncodeError("busy", 0))
		}
	default:
		c.Send(proto.EncodeError("unknown_type", 0))
	}
}

// writePump is the ONLY goroutine that writes to conn.
func (c *Client) writePump() {
	ping := time.NewTicker(pingPeriod)
	defer func() {
		ping.Stop()
		c.Close()
	}()
	for {
		select {
		case msg := <-c.send:
			c.conn.SetWriteDeadline(time.Now().Add(writeWait)) // a stuck peer can't block us forever
			if err := c.conn.WriteMessage(websocket.TextMessage, msg); err != nil {
				return
			}
		case <-ping.C:
			c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		case <-c.ctx.Done():
			c.conn.WriteControl(websocket.CloseMessage,
				websocket.FormatCloseMessage(websocket.CloseGoingAway, ""), time.Now().Add(time.Second))
			return
		}
	}
}
