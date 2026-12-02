package main

import (
	"context"
	"crypto/tls"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func TestGenerateStorageIDFormat(t *testing.T) {
	id, err := generateStorageID()
	if err != nil {
		t.Fatalf("generateStorageID returned error: %v", err)
	}

	const expectedLen = 22
	if len(id) != expectedLen {
		t.Fatalf("generateStorageID length = %d, want %d", len(id), expectedLen)
	}

	if matched := regexp.MustCompile(`^[A-Za-z0-9_-]+$`).MatchString(id); !matched {
		t.Fatalf("generateStorageID produced non-url-safe id %q", id)
	}
}

func TestGenerateStorageIDUniqueness(t *testing.T) {
	seen := make(map[string]struct{}, 128)

	for i := 0; i < 128; i++ {
		id, err := generateStorageID()
		if err != nil {
			t.Fatalf("generateStorageID returned error: %v", err)
		}
		if _, ok := seen[id]; ok {
			t.Fatalf("generateStorageID returned duplicate id %q", id)
		}
		seen[id] = struct{}{}
	}
}

func TestCleanupExpiredFilesRemovesOnlyExpiredEncFiles(t *testing.T) {
	tempDir := t.TempDir()
	originalDir := fileStorageDir
	fileStorageDir = tempDir
	defer func() {
		fileStorageDir = originalDir
	}()

	expiredPath := filepath.Join(tempDir, "expired.enc")
	futurePath := filepath.Join(tempDir, "future.enc")
	otherPath := filepath.Join(tempDir, "note.txt")

	for _, path := range []string{expiredPath, futurePath, otherPath} {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatalf("WriteFile(%s) error: %v", path, err)
		}
	}

	now := time.Now().UTC()
	if err := os.Chtimes(expiredPath, now, now.Add(-time.Minute)); err != nil {
		t.Fatalf("Chtimes expiredPath error: %v", err)
	}
	if err := os.Chtimes(futurePath, now, now.Add(time.Minute)); err != nil {
		t.Fatalf("Chtimes futurePath error: %v", err)
	}
	if err := os.Chtimes(otherPath, now, now.Add(-time.Minute)); err != nil {
		t.Fatalf("Chtimes otherPath error: %v", err)
	}

	if err := cleanupExpiredFiles(now); err != nil {
		t.Fatalf("cleanupExpiredFiles() error: %v", err)
	}

	if _, err := os.Stat(expiredPath); !os.IsNotExist(err) {
		t.Fatalf("expired .enc file should be removed, got err=%v", err)
	}
	if _, err := os.Stat(futurePath); err != nil {
		t.Fatalf("future .enc file should remain, got err=%v", err)
	}
	if _, err := os.Stat(otherPath); err != nil {
		t.Fatalf("non-.enc file should remain, got err=%v", err)
	}
}

func TestRedisURLOverridesLegacySettings(t *testing.T) {
	t.Setenv("REDIS_URL", "rediss://app:p%40ss@cache.example:6321/4")
	t.Setenv("REDISHOST", "ignored.example:6379")
	t.Setenv("REDISUSER", "ignored")
	t.Setenv("REDISPASS", "ignored")
	t.Setenv("REDIS_TLS", "invalid but ignored")
	t.Setenv("REDIS_TLS_SERVER_NAME", "tls.example")
	opts, err := redisOptionsFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if opts.Addr != "cache.example:6321" || opts.Username != "app" || opts.Password != "p@ss" || opts.DB != 4 {
		t.Fatal("Redis URL did not supply the endpoint, ACL credentials, and database")
	}
	if opts.TLSConfig == nil || opts.TLSConfig.ServerName != "tls.example" ||
		opts.TLSConfig.MinVersion != tls.VersionTLS12 || opts.TLSConfig.InsecureSkipVerify || opts.TLSConfig.RootCAs != nil {
		t.Fatal("rediss URL did not configure verified TLS with system roots")
	}

	t.Setenv("REDIS_URL", "redis://cache.example:6321")
	t.Setenv("REDIS_TLS", "true")
	opts, err = redisOptionsFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if opts.TLSConfig != nil || opts.Username != "" || opts.Password != "" {
		t.Fatal("plaintext Redis URL inherited legacy TLS or ACL settings")
	}
}

func TestRedisLegacyTLSUsesTheHostname(t *testing.T) {
	t.Setenv("REDIS_URL", "")
	t.Setenv("REDISHOST", "cache.example:6379")
	t.Setenv("REDISUSER", "app")
	t.Setenv("REDISPASS", "password")
	t.Setenv("REDIS_TLS", "true")
	t.Setenv("REDIS_TLS_SERVER_NAME", "")
	opts, err := redisOptionsFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if opts.Addr != "cache.example:6379" || opts.Username != "app" || opts.Password != "password" || opts.DB != 0 {
		t.Fatal("legacy settings did not supply the endpoint, ACL credentials and default database")
	}
	if opts.TLSConfig == nil || opts.TLSConfig.ServerName != "cache.example" {
		t.Fatal("legacy TLS did not use the Redis hostname for verification")
	}
}

func TestWatchConflictRetryDoesNotReplayAmbiguousOutcome(t *testing.T) {
	calls := 0
	err := retryWatchConflicts(t.Context(), func() error {
		calls++
		switch calls {
		case 1:
			return redis.TxFailedErr
		case 2:
			return io.ErrUnexpectedEOF
		default:
			t.Fatal("retried a write whose result was unknown")
			return nil
		}
	})
	if err != io.ErrUnexpectedEOF || calls != 2 {
		t.Fatalf("got %d attempts and %v, want one conflict retry and the transport error", calls, err)
	}
}

func TestWatchConflictRetryHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := retryWatchConflicts(ctx, func() error {
		if ctx.Err() != nil {
			t.Fatal("retried a write after cancellation")
		}
		cancel()
		return redis.TxFailedErr
	})
	if err != context.Canceled {
		t.Fatalf("got %v, want context cancellation", err)
	}
}
