package main

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

var (
	liveTestReaderPub = base64.RawURLEncoding.EncodeToString(append([]byte{4, 1}, make([]byte, 63)...))
	liveTestSenderPub = base64.RawURLEncoding.EncodeToString(append([]byte{4, 2}, make([]byte, 63)...))
	liveTestMAC       = strings.Repeat("A", 43)
)

const liveTestPayload = "AAECAwQFBgcICQoL.AAECAwQFBgcICQoLDA0ODw"

type liveTestInfo struct {
	IP        string `json:"ip"`
	Network   string `json:"network"`
	Country   string `json:"country"`
	UserAgent string `json:"userAgent"`
}

type liveTestMessage struct {
	Type      string        `json:"type"`
	Room      string        `json:"room"`
	ExpiresAt int64         `json:"expiresAt"`
	Pub       string        `json:"pub"`
	MAC       string        `json:"mac"`
	Payload   string        `json:"payload"`
	Info      *liveTestInfo `json:"info"`
	Code      string        `json:"code"`
	Reason    string        `json:"reason"`
}

func newLiveTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/live/ws", newLiveHub().serveHTTP)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func connectLiveTest(t *testing.T, server *httptest.Server, role, room, ip string) *websocket.Conn {
	t.Helper()
	query := url.Values{"role": {role}}
	if room != "" {
		query.Set("room", room)
	}
	header := http.Header{"Origin": {server.URL}, "User-Agent": {"Live Share Test"}}
	header.Set("X-Forwarded-For", ip)
	dialer := websocket.Dialer{HandshakeTimeout: 3 * time.Second}
	conn, response, err := dialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/api/live/ws?"+query.Encode(), header)
	if err != nil {
		if response != nil {
			response.Body.Close()
		}
		t.Fatalf("connect %s: %v", role, err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func sendLiveTest(t *testing.T, conn *websocket.Conn, typ string, fields ...string) {
	t.Helper()
	message := map[string]string{"type": typ}
	for i := 0; i < len(fields); i += 2 {
		message[fields[i]] = fields[i+1]
	}
	if err := conn.SetWriteDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := conn.WriteJSON(message); err != nil {
		t.Fatalf("send %s: %v", typ, err)
	}
}

func readLiveTest(t *testing.T, conn *websocket.Conn, typ string) liveTestMessage {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var message liveTestMessage
	if err := conn.ReadJSON(&message); err != nil {
		t.Fatalf("read %s: %v", typ, err)
	}
	if message.Type != typ {
		t.Fatalf("got type %q, want %q (message: %+v)", message.Type, typ, message)
	}
	return message
}

func assertLiveTestSocketClosed(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_, _, err := conn.ReadMessage()
	var closeErr *websocket.CloseError
	if !errors.As(err, &closeErr) {
		t.Fatalf("expected WebSocket close, got %v", err)
	}
}

func assertLiveTestError(t *testing.T, conn *websocket.Conn, code string) {
	t.Helper()
	if got := readLiveTest(t, conn, "error").Code; got != code {
		t.Fatalf("got error code %q, want %q", got, code)
	}
	assertLiveTestSocketClosed(t, conn)
}

func assertLiveTestClosed(t *testing.T, conn *websocket.Conn, reason string) {
	t.Helper()
	if got := readLiveTest(t, conn, "closed").Reason; got != reason {
		t.Fatalf("got close reason %q, want %q", got, reason)
	}
	assertLiveTestSocketClosed(t, conn)
}

func startLiveTest(t *testing.T, server *httptest.Server, ip string) (*websocket.Conn, string) {
	t.Helper()
	sender := connectLiveTest(t, server, "sender", "", ip)
	return sender, readLiveTest(t, sender, "room").Room
}

func joinLiveTest(t *testing.T, server *httptest.Server, room string) *websocket.Conn {
	t.Helper()
	reader := connectLiveTest(t, server, "reader", room, "192.168.10.2")
	sendLiveTest(t, reader, "hello", "pub", liveTestReaderPub)
	return reader
}

func confirmLiveTest(t *testing.T, sender, reader *websocket.Conn) {
	t.Helper()
	sendLiveTest(t, sender, "hello", "pub", liveTestSenderPub)
	if got := readLiveTest(t, reader, "hello").Pub; got != liveTestSenderPub {
		t.Fatal("sender public key changed in transit")
	}
	sendLiveTest(t, reader, "confirm", "mac", liveTestMAC)
	if got := readLiveTest(t, sender, "confirm").MAC; got != liveTestMAC {
		t.Fatal("confirmation MAC changed in transit")
	}
}

func TestLiveShareCreatesRoom(t *testing.T) {
	server := newLiveTestServer(t)
	now := time.Now()
	sender := connectLiveTest(t, server, "sender", "", "")
	message := readLiveTest(t, sender, "room")
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(message.Room) {
		t.Fatalf("invalid room ID %q", message.Room)
	}
	if want := now.Add(time.Hour).Unix(); message.ExpiresAt < want || message.ExpiresAt > time.Now().Add(time.Hour).Unix() {
		t.Fatalf("room expires at %d, want one hour after creation", message.ExpiresAt)
	}
	_, second := startLiveTest(t, server, "")
	if second == message.Room {
		t.Fatal("two senders received the same room")
	}
}

func TestLiveShareUnknownRoom(t *testing.T) {
	server := newLiveTestServer(t)
	reader := connectLiveTest(t, server, "reader", strings.Repeat("0", 32), "")
	assertLiveTestError(t, reader, "not_found")
}

func TestLiveShareDelivery(t *testing.T) {
	server := newLiveTestServer(t)
	sender, room := startLiveTest(t, server, "")
	reader := joinLiveTest(t, server, room)
	message := readLiveTest(t, sender, "reader")
	if message.Pub != liveTestReaderPub {
		t.Fatal("reader public key changed in transit")
	}
	want := liveTestInfo{IP: "192.168.10.2", Network: "Private/VPN network", UserAgent: "Live Share Test"}
	if message.Info == nil || *message.Info != want {
		t.Fatalf("got reader info %+v, want %+v", message.Info, want)
	}
	confirmLiveTest(t, sender, reader)
	sendLiveTest(t, sender, "release", "payload", liveTestPayload)
	if got := readLiveTest(t, reader, "secret").Payload; got != liveTestPayload {
		t.Fatal("encrypted payload changed in transit")
	}
	assertLiveTestError(t, connectLiveTest(t, server, "reader", room, ""), "busy")
	sendLiveTest(t, reader, "received")
	readLiveTest(t, sender, "delivered")
	assertLiveTestClosed(t, sender, "delivered")
	assertLiveTestClosed(t, reader, "delivered")
	assertLiveTestError(t, connectLiveTest(t, server, "reader", room, ""), "not_found")
}

func TestLiveShareDenialLetsAnotherReaderJoin(t *testing.T) {
	server := newLiveTestServer(t)
	sender, room := startLiveTest(t, server, "")
	first := joinLiveTest(t, server, room)
	readLiveTest(t, sender, "reader")
	sendLiveTest(t, sender, "deny")
	readLiveTest(t, first, "denied")
	assertLiveTestSocketClosed(t, first)
	second := joinLiveTest(t, server, room)
	readLiveTest(t, sender, "reader")
	confirmLiveTest(t, sender, second)
}

func TestLiveShareOnlyOnePendingReader(t *testing.T) {
	server := newLiveTestServer(t)
	sender, room := startLiveTest(t, server, "")
	first := joinLiveTest(t, server, room)
	readLiveTest(t, sender, "reader")
	assertLiveTestError(t, connectLiveTest(t, server, "reader", room, ""), "busy")
	confirmLiveTest(t, sender, first)
}

func TestLiveShareSenderDisconnectClosesRoom(t *testing.T) {
	server := newLiveTestServer(t)
	sender, room := startLiveTest(t, server, "")
	reader := joinLiveTest(t, server, room)
	readLiveTest(t, sender, "reader")
	sender.Close()
	assertLiveTestClosed(t, reader, "sender_left")
	assertLiveTestError(t, connectLiveTest(t, server, "reader", room, ""), "not_found")
}

func TestLiveShareReaderDisconnectBeforeReleaseReopensRoom(t *testing.T) {
	server := newLiveTestServer(t)
	sender, room := startLiveTest(t, server, "")
	reader := joinLiveTest(t, server, room)
	readLiveTest(t, sender, "reader")
	reader.Close()
	readLiveTest(t, sender, "reader_left")
	second := joinLiveTest(t, server, room)
	readLiveTest(t, sender, "reader")
	confirmLiveTest(t, sender, second)
}

func TestLiveShareReaderDisconnectAfterReleaseClosesRoom(t *testing.T) {
	server := newLiveTestServer(t)
	sender, room := startLiveTest(t, server, "")
	reader := joinLiveTest(t, server, room)
	readLiveTest(t, sender, "reader")
	confirmLiveTest(t, sender, reader)
	sendLiveTest(t, sender, "release", "payload", liveTestPayload)
	readLiveTest(t, reader, "secret")
	reader.Close()
	assertLiveTestClosed(t, sender, "reader_left")
	assertLiveTestError(t, connectLiveTest(t, server, "reader", room, ""), "not_found")
}

func TestLiveShareRejectsInvalidReaderMessages(t *testing.T) {
	for _, tc := range []struct {
		name string
		pub  string
		mac  string
	}{
		{name: "short public key", pub: "AA"},
		{name: "padded public key", pub: liveTestReaderPub + "="},
		{name: "short MAC", pub: liveTestReaderPub, mac: "AA"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newLiveTestServer(t)
			sender, room := startLiveTest(t, server, "")
			reader := connectLiveTest(t, server, "reader", room, "")
			sendLiveTest(t, reader, "hello", "pub", tc.pub)
			if tc.mac != "" {
				readLiveTest(t, sender, "reader")
				sendLiveTest(t, sender, "hello", "pub", liveTestSenderPub)
				readLiveTest(t, reader, "hello")
				sendLiveTest(t, reader, "confirm", "mac", tc.mac)
			}
			assertLiveTestError(t, reader, "bad_request")
			readLiveTest(t, sender, "reader_left")
		})
	}
}

func TestLiveShareRejectsInvalidRelease(t *testing.T) {
	for _, tc := range []struct {
		name      string
		payload   string
		confirmed bool
	}{
		{name: "not confirmed", payload: liveTestPayload},
		{name: "missing separator", payload: "AAAA", confirmed: true},
		{name: "invalid alphabet", payload: "AB.AA+_", confirmed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newLiveTestServer(t)
			sender, room := startLiveTest(t, server, "")
			reader := joinLiveTest(t, server, room)
			readLiveTest(t, sender, "reader")
			if tc.confirmed {
				confirmLiveTest(t, sender, reader)
			}
			sendLiveTest(t, sender, "release", "payload", tc.payload)
			assertLiveTestError(t, sender, "bad_request")
			assertLiveTestClosed(t, reader, "sender_left")
		})
	}
}

func TestLiveShareRejectsCrossOriginUpgrade(t *testing.T) {
	server := newLiveTestServer(t)
	dialer := websocket.Dialer{HandshakeTimeout: 3 * time.Second}
	conn, response, err := dialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/api/live/ws?role=sender", http.Header{"Origin": {"https://other.example"}})
	if err == nil {
		conn.Close()
		t.Fatal("cross-origin WebSocket connection was accepted")
	}
	if response == nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("got HTTP %d, want 403", response.StatusCode)
	}
}

func TestLiveShareRejectsGETWithoutUpgrade(t *testing.T) {
	server := newLiveTestServer(t)
	response, err := server.Client().Get(server.URL + "/api/live/ws?role=sender")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode < 400 || response.StatusCode >= 500 {
		t.Fatalf("got HTTP %d, want 4xx", response.StatusCode)
	}
}

func TestLiveShareRoomLimits(t *testing.T) {
	perIP, total := liveRoomsPerIP, liveRoomCapacity
	liveRoomsPerIP, liveRoomCapacity = 1, 2
	t.Cleanup(func() { liveRoomsPerIP, liveRoomCapacity = perIP, total })
	server := newLiveTestServer(t)
	first, room := startLiveTest(t, server, "192.168.10.1")
	reader := joinLiveTest(t, server, room)
	readLiveTest(t, first, "reader")
	assertLiveTestError(t, connectLiveTest(t, server, "sender", "", "192.168.10.1"), "capacity")
	startLiveTest(t, server, "192.168.10.2")
	assertLiveTestError(t, connectLiveTest(t, server, "sender", "", "192.168.10.3"), "capacity")
	first.Close()
	assertLiveTestClosed(t, reader, "sender_left")
	startLiveTest(t, server, "192.168.10.1")
}

func TestLiveShareRoomExpires(t *testing.T) {
	ttl := liveRoomTTL
	liveRoomTTL = 300 * time.Millisecond
	t.Cleanup(func() { liveRoomTTL = ttl })
	server := newLiveTestServer(t)
	sender, room := startLiveTest(t, server, "")
	reader := joinLiveTest(t, server, room)
	readLiveTest(t, sender, "reader")
	assertLiveTestClosed(t, sender, "expired")
	assertLiveTestClosed(t, reader, "expired")
	assertLiveTestError(t, connectLiveTest(t, server, "reader", room, ""), "not_found")
}

func TestLiveShareFrameLimit(t *testing.T) {
	limit := liveReadLimit
	liveReadLimit = 256
	t.Cleanup(func() { liveReadLimit = limit })
	server := newLiveTestServer(t)
	sender, room := startLiveTest(t, server, "")
	reader := joinLiveTest(t, server, room)
	readLiveTest(t, sender, "reader")
	confirmLiveTest(t, sender, reader)
	sendLiveTest(t, sender, "release", "payload", "AAAA."+strings.Repeat("A", 256))
	assertLiveTestSocketClosed(t, sender)
	assertLiveTestClosed(t, reader, "sender_left")
}
