package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

var (
	liveRoomTTL      = time.Hour
	liveReadLimit    = int64(128 * 1024)
	liveRoomsPerIP   = 10
	liveRoomCapacity = 10_000
	livePingInterval = 30 * time.Second
	liveReadTimeout  = 75 * time.Second
	liveCloseGrace   = 2 * time.Second

	liveUpgrader = websocket.Upgrader{HandshakeTimeout: liveWriteTimeout}
)

const liveWriteTimeout = 5 * time.Second

type liveState uint8

const (
	liveOpen liveState = iota
	liveAwaitReaderHello
	liveAwaitSenderHello
	liveAwaitConfirm
	liveConfirmed
	liveReleased
)

type liveRequest struct {
	Type    string `json:"type"`
	Pub     string `json:"pub"`
	MAC     string `json:"mac"`
	Payload string `json:"payload"`
}

type liveMessage struct {
	Type      string          `json:"type"`
	Room      string          `json:"room,omitempty"`
	ExpiresAt int64           `json:"expiresAt,omitempty"`
	Pub       string          `json:"pub,omitempty"`
	MAC       string          `json:"mac,omitempty"`
	Payload   string          `json:"payload,omitempty"`
	Info      *liveReaderInfo `json:"info,omitempty"`
	Code      string          `json:"code,omitempty"`
	Reason    string          `json:"reason,omitempty"`
}

type liveReaderInfo struct {
	IP        string `json:"ip"`
	Network   string `json:"network"`
	Country   string `json:"country"`
	UserAgent string `json:"userAgent"`
}

type livePeer struct {
	conn *websocket.Conn
	out  chan liveMessage
	room *liveRoom
	// closing is set once the close frame is sent; reads no longer extend the deadline.
	closing atomic.Bool
}

type liveRoom struct {
	id     string
	ip     string
	sender *livePeer
	reader *livePeer
	state  liveState
	timer  *time.Timer
}

type liveHub struct {
	// mu guards the registry, room state, and all enqueues and closes of peer queues.
	mu       sync.Mutex
	rooms    map[string]*liveRoom
	perIP    map[string]int
	stopping bool
	peers    sync.WaitGroup

	ttl          time.Duration
	readLimit    int64
	roomsPerIP   int
	capacity     int
	pingInterval time.Duration
	readTimeout  time.Duration
}

func newLiveHub() *liveHub {
	return &liveHub{
		rooms:        make(map[string]*liveRoom),
		perIP:        make(map[string]int),
		ttl:          liveRoomTTL,
		readLimit:    liveReadLimit,
		roomsPerIP:   liveRoomsPerIP,
		capacity:     liveRoomCapacity,
		pingInterval: livePingInterval,
		readTimeout:  liveReadTimeout,
	}
}

func (h *liveHub) shutdown() <-chan struct{} {
	h.mu.Lock()
	h.stopping = true
	for _, room := range h.rooms {
		h.closeRoom(room, "shutdown")
	}
	h.mu.Unlock()

	drained := make(chan struct{})
	go func() {
		h.peers.Wait()
		close(drained)
	}()
	return drained
}

func (h *liveHub) serveHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	if h.stopping {
		h.mu.Unlock()
		http.Error(w, "Server is shutting down", http.StatusServiceUnavailable)
		return
	}
	h.peers.Add(1)
	h.mu.Unlock()
	defer h.peers.Done()

	conn, err := liveUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	peer := &livePeer{conn: conn, out: make(chan liveMessage, 8)}
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		h.write(peer)
	}()
	defer func() {
		h.disconnect(peer)
		<-writerDone
		// Complete the close handshake: wait briefly for the client's close frame
		// so proxies flush the final message before the connection drops.
		if conn.SetReadDeadline(time.Now().Add(liveCloseGrace)) == nil {
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					break
				}
			}
		}
		conn.Close()
	}()

	query := r.URL.Query()
	role, roomID, ip := query.Get("role"), query.Get("room"), extractClientIP(r)
	if !h.admit(peer, role, roomID, ip) {
		return
	}

	conn.SetReadLimit(h.readLimit)
	refreshDeadline := func() error {
		if peer.closing.Load() {
			return nil
		}
		return conn.SetReadDeadline(time.Now().Add(h.readTimeout))
	}
	conn.SetPongHandler(func(string) error { return refreshDeadline() })
	if refreshDeadline() != nil {
		return
	}
	for {
		frameType, data, err := conn.ReadMessage()
		if err != nil || refreshDeadline() != nil {
			return
		}
		var request liveRequest
		if frameType != websocket.TextMessage || json.Unmarshal(data, &request) != nil || !request.valid() {
			h.mu.Lock()
			h.depart(peer, liveMessage{Type: "error", Code: "bad_request"})
			h.mu.Unlock()
			return
		}
		if role == "reader" && request.Type == "hello" {
			if !h.readerHello(r.Context(), peer, request.Pub, ip, r.UserAgent()) {
				return
			}
		} else if !h.relay(peer, request) {
			return
		}
	}
}

func (h *liveHub) write(peer *livePeer) {
	ping := time.NewTicker(h.pingInterval)
	defer ping.Stop()
	for {
		select {
		case message, ok := <-peer.out:
			deadline := time.Now().Add(liveWriteTimeout)
			if !ok {
				// Send the close frame but keep the connection open for the
				// client's reply; serveHTTP closes it after the grace period.
				peer.closing.Store(true)
				peer.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), deadline)
				peer.conn.SetReadDeadline(time.Now().Add(liveCloseGrace))
				return
			}
			if peer.conn.SetWriteDeadline(deadline) != nil || peer.conn.WriteJSON(message) != nil {
				peer.conn.Close()
				return
			}
		case <-ping.C:
			if peer.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(liveWriteTimeout)) != nil {
				peer.conn.Close()
				return
			}
		}
	}
}

func (p *livePeer) send(message liveMessage) {
	select {
	case p.out <- message:
	default:
		// A slow or stalled peer cannot block the room registry or grow the queue.
		p.conn.Close()
	}
}

func (p *livePeer) finish(message liveMessage) {
	if message.Type != "" {
		p.send(message)
	}
	p.room = nil
	close(p.out)
}

func (h *liveHub) admit(peer *livePeer, role, id, ip string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopping {
		peer.finish(liveMessage{Type: "closed", Reason: "shutdown"})
		return false
	}
	switch {
	case role == "sender" && id == "":
		if len(h.rooms) >= h.capacity || h.perIP[ip] >= h.roomsPerIP {
			peer.finish(liveMessage{Type: "error", Code: "capacity"})
			return false
		}
		var random [16]byte
		for {
			if _, err := rand.Read(random[:]); err != nil {
				peer.finish(liveMessage{Type: "error", Code: "capacity"})
				return false
			}
			id = hex.EncodeToString(random[:])
			if h.rooms[id] == nil {
				break
			}
		}
		room := &liveRoom{id: id, ip: ip, sender: peer}
		h.rooms[id] = room
		h.perIP[ip]++
		peer.room = room
		expiresAt := time.Now().Add(h.ttl)
		room.timer = time.AfterFunc(time.Until(expiresAt), func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			if h.rooms[id] == room {
				h.closeRoom(room, "expired")
			}
		})
		peer.send(liveMessage{Type: "room", Room: id, ExpiresAt: expiresAt.Unix()})
		return true
	case role == "reader" && validLiveRoomID(id):
		room := h.rooms[id]
		if room == nil {
			peer.finish(liveMessage{Type: "error", Code: "not_found"})
			return false
		}
		if room.state != liveOpen {
			peer.finish(liveMessage{Type: "error", Code: "busy"})
			return false
		}
		room.reader, room.state = peer, liveAwaitReaderHello
		peer.room = room
		return true
	default:
		peer.finish(liveMessage{Type: "error", Code: "bad_request"})
		return false
	}
}

func (h *liveHub) readerHello(ctx context.Context, peer *livePeer, pub, ip, agent string) bool {
	h.mu.Lock()
	room := peer.room
	if room == nil || room.state != liveAwaitReaderHello {
		h.depart(peer, liveMessage{Type: "error", Code: "bad_request"})
		h.mu.Unlock()
		return false
	}
	h.mu.Unlock()

	info := &liveReaderInfo{
		IP:        ip,
		Network:   resolveClientNetwork(ctx, ip),
		Country:   getPublicNetworkDetails(ctx, ip).country,
		UserAgent: agent,
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if peer.room != room {
		return false
	}
	room.state = liveAwaitSenderHello
	room.sender.send(liveMessage{Type: "reader", Pub: pub, Info: info})
	return true
}

func (h *liveHub) relay(peer *livePeer, request liveRequest) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	room := peer.room
	if room == nil {
		return false
	}

	if peer == room.sender {
		switch {
		case request.Type == "hello" && room.state == liveAwaitSenderHello:
			room.state = liveAwaitConfirm
			room.reader.send(liveMessage{Type: "hello", Pub: request.Pub})
			return true
		case request.Type == "deny" && room.state >= liveAwaitSenderHello && room.state < liveReleased:
			room.reader.finish(liveMessage{Type: "denied"})
			room.reader, room.state = nil, liveOpen
			return true
		case request.Type == "release" && room.state == liveConfirmed:
			room.state = liveReleased
			room.reader.send(liveMessage{Type: "secret", Payload: request.Payload})
			return true
		}
	} else {
		switch {
		case request.Type == "confirm" && room.state == liveAwaitConfirm:
			room.state = liveConfirmed
			room.sender.send(liveMessage{Type: "confirm", MAC: request.MAC})
			return true
		case request.Type == "received" && room.state == liveReleased:
			room.sender.send(liveMessage{Type: "delivered"})
			h.closeRoom(room, "delivered")
			return false
		}
	}
	h.depart(peer, liveMessage{Type: "error", Code: "bad_request"})
	return false
}

func (h *liveHub) disconnect(peer *livePeer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.depart(peer, liveMessage{})
}

// depart closes one peer's queue and propagates the departure to the room.
// A peer detached by a prior room event must not affect its replacement.
func (h *liveHub) depart(peer *livePeer, message liveMessage) {
	room := peer.room
	if room == nil {
		return
	}
	peer.finish(message)
	switch {
	case peer == room.sender:
		h.closeRoom(room, "sender_left")
	case room.state == liveReleased:
		h.closeRoom(room, "reader_left")
	default:
		room.reader, room.state = nil, liveOpen
		room.sender.send(liveMessage{Type: "reader_left"})
	}
}

func (h *liveHub) closeRoom(room *liveRoom, reason string) {
	delete(h.rooms, room.id)
	h.perIP[room.ip]--
	if h.perIP[room.ip] == 0 {
		delete(h.perIP, room.ip)
	}
	room.timer.Stop()
	message := liveMessage{Type: "closed", Reason: reason}
	if room.sender.room != nil {
		room.sender.finish(message)
	}
	if room.reader != nil && room.reader.room != nil {
		room.reader.finish(message)
	}
}

func validLiveRoomID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func (request liveRequest) valid() bool {
	switch request.Type {
	case "hello":
		return len(request.Pub) == base64.RawURLEncoding.EncodedLen(65) && validLiveBase64URL(request.Pub)
	case "confirm":
		return len(request.MAC) == base64.RawURLEncoding.EncodedLen(32) && validLiveBase64URL(request.MAC)
	case "release":
		iv, ct, ok := strings.Cut(request.Payload, ".")
		return ok && validLiveBase64URL(iv) && validLiveBase64URL(ct)
	case "deny", "received":
		return true
	default:
		return false
	}
}

// Validate raw base64url without decoding or copying the ciphertext.
func validLiveBase64URL(s string) bool {
	if len(s) == 0 || len(s)%4 == 1 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	bits := len(s) % 4
	if bits == 0 {
		return true
	}
	// The final character must have zero unused bits: four for a two-character
	// tail, two for a three-character tail.
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	last := strings.IndexByte(alphabet, s[len(s)-1])
	mask := (1 << (8 - 2*bits)) - 1
	return last&mask == 0
}
