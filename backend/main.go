package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"
)

const defaultDuration = 86400 * 7 // keep for 1 week
const maxDuration = 86400 * 30    // keep for 1 month

func envEnabled(name string) bool { return os.Getenv(name) == "true" }

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	listenAddr := os.Getenv("LISTEN_ADDR")
	if listenAddr == "" {
		listenAddr = "127.0.0.1:8080"
	}
	filesEnabled := envEnabled("FILE_SHARING_ENABLED")
	if filesEnabled && fileStorageDir == "" {
		return errors.New("FILE_STORAGE_DIR is required when file sharing is enabled")
	}
	opts, err := redisOptionsFromEnv()
	if err != nil {
		return err
	}
	redisClient = redis.NewClient(opts)
	defer redisClient.Close()

	hub := newLiveHub()
	ping := func(ctx context.Context) error { return redisClient.Ping(ctx).Err() }
	server := &http.Server{
		Addr:              listenAddr,
		Handler:           newAppHandler(hub, ping, envEnabled("DEBUG"), filesEnabled),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	appStats.Start(ctx)
	if filesEnabled {
		go runFileJanitorLoop(ctx)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.ListenAndServe() }()
	select {
	case err := <-serveErr:
		return err
	case <-ctx.Done():
		stop() // A second signal can terminate a stuck shutdown.
		return shutdownServer(server, hub)
	}
}

func newAppHandler(hub *liveHub, ping func(context.Context) error, debug, fileSharing bool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/live/ws", hub.serveHTTP)
	mux.HandleFunc("/api/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			code, body := apiError(http.StatusMethodNotAllowed, "Only GET is allowed for health checks")
			writeAPIResponse(w, code, body)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		w.Header().Set("Cache-Control", "no-store")
		if err := ping(ctx); err != nil {
			writeAPIResponse(w, http.StatusServiceUnavailable, []byte(`{"status":"unavailable"}`))
			return
		}
		writeAPIResponse(w, http.StatusOK, []byte(`{"status":"ok"}`))
	})
	mux.Handle("/api/", apiHandler{debug: debug, fileSharing: fileSharing})
	return mux
}

func shutdownServer(server *http.Server, hub *liveHub) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	drained := hub.shutdown()
	if err := server.Shutdown(ctx); err != nil {
		return err
	}
	// Server.Shutdown does not wait for hijacked WebSocket connections.
	select {
	case <-drained:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
