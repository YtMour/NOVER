// Package ratelimit provides the two rate-limit backends used by the NOVER API:
// a process-local fixed-window counter and an optional Redis-backed shared
// counter so several instances agree on the same quota.
//
// Both backends keep the API contract of v0.8.0: the first `limit` requests in a
// window pass, the next one is denied, and a denial reports how long the caller
// should wait.
package ratelimit

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/YtMour/NOVER/server/internal/redisx"
)

// Limiter is the shared contract for the rate-limit backends.
type Limiter interface {
	// Allow consumes one unit for key and reports whether the request may
	// proceed. When allowed is false, retry is how long the caller should wait
	// before retrying (used for the Retry-After header). An error means the
	// backend is unavailable and the caller may fall back.
	Allow(ctx context.Context, key string, limit int, window time.Duration) (allowed bool, retry time.Duration, err error)
}

const (
	// maximumEntries bounds the memory backend so a hostile client cannot grow
	// the map without limit.
	maximumEntries = 50_000
	// cleanupInterval throttles scanning the map for expired windows.
	cleanupInterval = time.Minute
)

type memoryEntry struct {
	count  int
	start  time.Time
	window time.Duration
}

// Memory is the process-local fixed-window limiter. It matches the v0.8.0
// behavior exactly, including the entry cap and the cleanup cadence.
type Memory struct {
	mu          sync.Mutex
	entries     map[string]memoryEntry
	lastCleanup time.Time
}

// NewMemory returns an empty process-local limiter.
func NewMemory() *Memory {
	return &Memory{entries: make(map[string]memoryEntry)}
}

// Allow implements Limiter. It never fails: the in-memory backend has no
// external dependency.
func (m *Memory) Allow(_ context.Context, key string, limit int, window time.Duration) (bool, time.Duration, error) {
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if now.Sub(m.lastCleanup) >= cleanupInterval {
		for entryKey, entry := range m.entries {
			if now.Sub(entry.start) >= entry.window {
				delete(m.entries, entryKey)
			}
		}
		m.lastCleanup = now
	}
	entry, exists := m.entries[key]
	if !exists || now.Sub(entry.start) >= window {
		if !exists && len(m.entries) >= maximumEntries {
			return false, window, nil
		}
		m.entries[key] = memoryEntry{count: 1, start: now, window: window}
		return true, 0, nil
	}
	if entry.count >= limit {
		retry := window - now.Sub(entry.start)
		if retry <= 0 {
			retry = time.Second
		}
		return false, retry, nil
	}
	entry.count++
	m.entries[key] = entry
	return true, 0, nil
}

// Redis shares counters across instances. INCR is the atomic primitive: a
// counter that starts at 1 gets its window TTL, and every later request reads
// the same value, so instance B sees instance A's traffic.
type Redis struct {
	client *redisx.Client
}

// NewRedis wraps an existing client. The client owns the connection.
func NewRedis(client *redisx.Client) *Redis {
	return &Redis{client: client}
}

// Ping reports whether the shared backend currently answers.
func (r *Redis) Ping(ctx context.Context) error {
	if r == nil || r.client == nil {
		return errors.New("ratelimit: redis client is nil")
	}
	return r.client.Ping(ctx)
}

// Close releases the underlying connection.
func (r *Redis) Close() error {
	if r == nil || r.client == nil {
		return nil
	}
	return r.client.Close()
}

// Allow implements Limiter. Redis failures are returned, never swallowed: the
// API layer decides whether to fall back to Memory.
func (r *Redis) Allow(ctx context.Context, key string, limit int, window time.Duration) (bool, time.Duration, error) {
	seconds := int(math.Ceil(window.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	count, err := r.client.Incr(ctx, key)
	if err != nil {
		return false, 0, fmt.Errorf("ratelimit: redis INCR %q: %w", key, err)
	}
	if count == 1 {
		if _, err := r.client.Expire(ctx, key, seconds); err != nil {
			// A counter without a TTL would lock the key out forever, so drop it
			// and let the API layer fall back instead.
			_, _ = r.client.Del(ctx, key)
			return false, 0, fmt.Errorf("ratelimit: redis EXPIRE %q: %w", key, err)
		}
	}
	if count <= int64(limit) {
		return true, 0, nil
	}
	// The request is already denied by the counter, so a TTL failure must not
	// turn into an error: converting a deny into a fallback would let the
	// request through.
	ttl, err := r.client.TTL(ctx, key)
	if err != nil || ttl <= 0 {
		return false, window, nil
	}
	return false, ttl, nil
}

var (
	_ Limiter = (*Memory)(nil)
	_ Limiter = (*Redis)(nil)
)
