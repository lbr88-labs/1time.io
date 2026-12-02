package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

const storageIDByteLen = 16
const storageIDLen = (storageIDByteLen*8 + 5) / 6
const maxStorageIDAttempts = 5
const redisTimeout = time.Second * 10
const fileJanitorInterval = 2 * time.Hour

var errStorageIDCollision = errors.New("failed to generate unique storage id")
var errStorageContention = errors.New("storage transaction contention")

var redisClient *redis.Client

func redisOptionsFromEnv() (*redis.Options, error) {
	opts := &redis.Options{
		DialTimeout:           3 * time.Second,
		ReadTimeout:           redisTimeout,
		WriteTimeout:          redisTimeout,
		ContextTimeoutEnabled: true,
		// In particular, never replay a write after losing the EXEC response.
		MaxRetries: -1,
	}

	var host string
	var useTLS bool
	if address := os.Getenv("REDIS_URL"); address != "" {
		u, err := url.Parse(address)
		if err != nil || u.Hostname() == "" || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" ||
			(u.Scheme != "redis" && u.Scheme != "rediss") {
			return nil, errors.New("invalid REDIS_URL: expected redis:// or rediss:// with host and optional database")
		}
		host = u.Hostname()
		port := u.Port()
		if port == "" {
			port = "6379"
		}
		opts.Addr = net.JoinHostPort(host, port)
		opts.Username = u.User.Username()
		opts.Password, _ = u.User.Password()
		if u.Path != "" && u.Path != "/" {
			opts.DB, err = strconv.Atoi(strings.TrimPrefix(u.Path, "/"))
			if err != nil || opts.DB < 0 {
				return nil, errors.New("invalid database in REDIS_URL")
			}
		}
		useTLS = u.Scheme == "rediss"
	} else {
		opts.Addr = os.Getenv("REDISHOST")
		opts.Username = os.Getenv("REDISUSER")
		opts.Password = os.Getenv("REDISPASS")
		if opts.Addr == "" {
			opts.Addr = "localhost:6379"
		}
		var err error
		host, _, err = net.SplitHostPort(opts.Addr)
		if err != nil || host == "" {
			return nil, errors.New("invalid REDISHOST: expected host:port")
		}
		switch os.Getenv("REDIS_TLS") {
		case "true":
			useTLS = true
		case "", "false":
		default:
			return nil, errors.New("REDIS_TLS must be true or false")
		}
	}

	if useTLS {
		serverName := os.Getenv("REDIS_TLS_SERVER_NAME")
		if serverName == "" {
			serverName = host
		}
		opts.TLSConfig = &tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12}
		// Use DialContext for both TCP and the TLS handshake; the Redis
		// client's default TLS dialer ignores the request context.
		dialer := &tls.Dialer{
			NetDialer: &net.Dialer{Timeout: opts.DialTimeout, KeepAlive: 5 * time.Minute},
			Config:    opts.TLSConfig,
		}
		opts.Dialer = dialer.DialContext
	}
	return opts, nil
}

func saveToStorage(ctx context.Context, value []byte, duration time.Duration) (newKey string, err error) {
	ctx, cancel := context.WithTimeout(ctx, redisTimeout)
	defer cancel()

	for attempt := 0; attempt < maxStorageIDAttempts; attempt++ {
		newKey, err = generateStorageID()
		if err != nil {
			return "", err
		}

		ok, setErr := redisClient.SetNX(ctx, getStoreKey(newKey), value, duration).Result()
		if setErr != nil {
			return "", setErr
		}
		if ok {
			return newKey, nil
		}
	}

	return "", errStorageIDCollision
}

func generateStorageID() (string, error) {
	var randomBytes [storageIDByteLen]byte
	if _, err := rand.Read(randomBytes[:]); err != nil {
		return "", err
	}

	return base64.RawURLEncoding.EncodeToString(randomBytes[:]), nil
}

func validStorageID(id string) bool {
	if len(id) != storageIDLen {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func validVerifier(value string) bool {
	if len(value) != 64 {
		return false
	}
	for i := range len(value) {
		c := value[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func getStoreKey(key string) string {
	return "messageKey" + key
}

func getFileStoreKey(key string) string {
	return "fileKey" + key
}

func getShareInfo(ctx context.Context, key string) (ShareInfo, string, error) {
	ctx, cancel := context.WithTimeout(ctx, redisTimeout)
	defer cancel()
	value, err := redisClient.Get(ctx, key).Bytes()
	if err == redis.Nil {
		return ShareInfo{}, "no message", nil
	}
	if err != nil {
		return ShareInfo{}, "", err
	}

	var info ShareInfo
	if err := json.Unmarshal(value, &info); err != nil {
		return ShareInfo{}, "", err
	}
	return info, "ok", nil
}

func consumeShare(ctx context.Context, key, hashedKey string) (storedShare, string, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, redisTimeout)
	defer cancel()

	var share storedShare
	var status string
	var finalRead bool
	err := retryWatchConflicts(ctx, func() error {
		return redisClient.Watch(ctx, func(tx *redis.Tx) error {
			value, err := tx.Get(ctx, key).Bytes()
			if err == redis.Nil {
				share, status, finalRead = storedShare{}, "no message", false
				return nil
			}
			if err != nil {
				return err
			}

			var current storedShare
			if err := json.Unmarshal(value, &current); err != nil {
				return err
			}
			if subtle.ConstantTimeCompare([]byte(current.HashedKey), []byte(hashedKey)) != 1 {
				share, status, finalRead = current, "wrong key", false
				return nil
			}

			ttl, err := tx.PTTL(ctx, key).Result()
			if err != nil {
				return err
			}
			if ttl <= 0 {
				share, status, finalRead = storedShare{}, "no message", false
				return nil
			}

			current.ReadCount++
			final := current.ReadCount >= normalizeMaxViews(current.MaxViews)
			_, err = tx.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
				if final {
					pipe.Del(ctx, key)
					return nil
				}
				updated, err := json.Marshal(current)
				if err != nil {
					return err
				}
				pipe.Set(ctx, key, updated, redis.KeepTTL)
				return nil
			})
			if err != nil {
				return err
			}
			share, status, finalRead = current, "ok", final
			return nil
		}, key)
	})
	return share, status, finalRead, err
}

// Only an explicit WATCH conflict proves that EXEC applied no writes.
func retryWatchConflicts(ctx context.Context, watch func() error) error {
	const retryWindow = 500 * time.Millisecond
	const maxDelay = 40 * time.Millisecond
	deadline := time.Now().Add(retryWindow)
	for delay := 5 * time.Millisecond; ; delay = min(delay*2, maxDelay) {
		if err := watch(); err != redis.TxFailedErr {
			return err
		}
		if time.Until(deadline) <= delay {
			return errStorageContention
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func runFileJanitorLoop(ctx context.Context) {
	if err := cleanupExpiredFiles(time.Now().UTC()); err != nil {
		log.Print("File storage cleanup failed")
	}

	ticker := time.NewTicker(fileJanitorInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if err := cleanupExpiredFiles(now.UTC()); err != nil {
				log.Print("File storage cleanup failed")
			}
		}
	}
}

func cleanupExpiredFiles(now time.Time) error {
	entries, err := os.ReadDir(fileStorageDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	for _, entry := range entries {
		if entry.IsDir() || len(entry.Name()) < 4 || entry.Name()[len(entry.Name())-4:] != ".enc" {
			continue
		}

		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.ModTime().After(now) {
			continue
		}

		filePath := fileStorageDir + string(os.PathSeparator) + entry.Name()
		if err := os.Remove(filePath); err != nil && !os.IsNotExist(err) {
			return err
		}
	}

	return nil
}
