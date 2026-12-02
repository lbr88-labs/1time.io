package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHealthzReadiness(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		code int
		body string
	}{
		{"ready", nil, http.StatusOK, `{"status":"ok"}`},
		{"unavailable", errors.New("private storage details"), http.StatusServiceUnavailable, `{"status":"unavailable"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			handler := newAppHandler(newLiveHub(), func(ctx context.Context) error {
				if deadline, ok := ctx.Deadline(); !ok || deadline.After(time.Now().Add(time.Second)) {
					t.Fatal("health check ping lacks a deadline within 1 second")
				}
				return tt.err
			}, false, false)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/healthz", nil))
			if rec.Code != tt.code || rec.Body.String() != tt.body {
				t.Fatalf("got %d %s, want %d %s", rec.Code, rec.Body.String(), tt.code, tt.body)
			}
		})
	}
}

func TestDebugRequiresLiteralTrue(t *testing.T) {
	for _, value := range []string{"", "false", "True", "1", " true ", "true"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("DEBUG", value)
			rec := httptest.NewRecorder()
			handler := newAppHandler(newLiveHub(), nil, envEnabled("DEBUG"), false)
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/ss", nil))
			if got := rec.Header().Get("Access-Control-Allow-Origin") == "*"; got != (value == "true") {
				t.Fatalf("debug headers for DEBUG=%q: %t", value, got)
			}
		})
	}
}

func TestLiveShareDrainsOnShutdown(t *testing.T) {
	hub := newLiveHub()
	server := httptest.NewServer(newAppHandler(hub, nil, false, false))
	t.Cleanup(server.Close)
	sender, room := startLiveTest(t, server, "192.168.10.1")
	reader := joinLiveTest(t, server, room)
	readLiveTest(t, sender, "reader")

	done := make(chan error, 1)
	go func() { done <- shutdownServer(server.Config, hub) }()
	assertLiveTestClosed(t, sender, "shutdown")
	assertLiveTestClosed(t, reader, "shutdown")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestLiveShareExchangesMessagesAfterHTTPServerTimeouts(t *testing.T) {
	server := httptest.NewUnstartedServer(newAppHandler(newLiveHub(), nil, false, false))
	const timeout = 100 * time.Millisecond
	server.Config.ReadHeaderTimeout = timeout
	server.Config.ReadTimeout = timeout
	server.Config.WriteTimeout = timeout
	server.Config.IdleTimeout = timeout
	server.Start()
	t.Cleanup(server.Close)
	sender, room := startLiveTest(t, server, "192.168.10.1")
	reader := joinLiveTest(t, server, room)
	readLiveTest(t, sender, "reader")

	time.Sleep(2 * timeout)
	confirmLiveTest(t, sender, reader)
}
