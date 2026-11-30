package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/YtMour/NOVER/server/internal/ratelimit"
	"github.com/YtMour/NOVER/server/internal/redisx"
	"github.com/go-chi/chi/v5/middleware"
)

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, apiError{Code: code, Message: message})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("request must contain one JSON value")
	}
	return nil
}

func (a *App) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *App) ready(w http.ResponseWriter, r *http.Request) {
	if err := a.db.Ping(r.Context()); err != nil {
		writeError(w, http.StatusServiceUnavailable, "database_unavailable", "The service is starting. Please try again shortly.")
		return
	}
	payload := map[string]string{"status": "ready"}
	// Redis is optional: report it, but never fail readiness because of it.
	if a.limit != nil && a.limit.redis != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 500*time.Millisecond)
		defer cancel()
		payload["redis"] = "ok"
		if err := a.limit.redis.Ping(ctx); err != nil {
			payload["redis"] = "unavailable"
		}
	}
	writeJSON(w, http.StatusOK, payload)
}

func randomID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s-%s-%s-%s-%s", hex.EncodeToString(b[0:4]), hex.EncodeToString(b[4:6]), hex.EncodeToString(b[6:8]), hex.EncodeToString(b[8:10]), hex.EncodeToString(b[10:16])), nil
}

func bearerToken(r *http.Request) string {
	parts := strings.SplitN(r.Header.Get("Authorization"), " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}
	return strings.TrimSpace(parts[1])
}

// rateLimiter is the API's single rate-limit entry point. It always owns the
// process-local Memory backend and, when REDIS_URL is configured, prefers the
// shared Redis counter so several instances agree on one quota.
//
// The zero-argument form keeps the v0.8.0 behavior (memory only); the variadic
// signature exists so call sites that only build the in-memory limiter, such as
// tests, keep working without a Redis URL.
type rateLimiter struct {
	memory *ratelimit.Memory
	redis  *ratelimit.Redis

	// startupErr records a failed boot-time ping so the App layer can log it
	// once, on the first rate-limited request.
	startupErr error

	logger    atomic.Pointer[slog.Logger]
	warnOnce  sync.Once
	skipUntil atomic.Int64
}

// redisFallbackCooldown is how long a failed Redis call is trusted to stay
// failed before it is tried again. Without it an outage would add a connect or
// command timeout to every rate-limited request.
const redisFallbackCooldown = 30 * time.Second

func newRateLimiter(redisURLs ...string) *rateLimiter {
	limiter := &rateLimiter{memory: ratelimit.NewMemory()}
	var raw string
	if len(redisURLs) > 0 {
		raw = strings.TrimSpace(redisURLs[0])
	}
	if raw == "" {
		return limiter
	}
	cfg, err := redisx.ParseURL(raw)
	if err != nil {
		// config.Load already rejects malformed URLs; this guards direct
		// construction (tests, future callers) instead of panicking.
		limiter.startupErr = err
		return limiter
	}
	limiter.redis = ratelimit.NewRedis(redisx.New(cfg))
	ctx, cancel := context.WithTimeout(context.Background(), redisx.DialTimeout)
	defer cancel()
	if err := limiter.redis.Ping(ctx); err != nil {
		// Keep the backend attached so a later Redis start is picked up, but
		// record the failure for a one-time warning at the App layer.
		limiter.startupErr = err
	}
	return limiter
}

// setLogger lets the App attach its slog logger so fallback warnings are
// recorded once, with the configured handler.
func (l *rateLimiter) setLogger(logger *slog.Logger) {
	if logger == nil {
		return
	}
	l.logger.Store(logger)
	if l.startupErr != nil {
		l.warnOnce.Do(func() {
			logger.Warn("shared rate limiter unavailable at startup, using in-memory fallback", "error", l.startupErr)
		})
	}
}

// allow reports whether the request may proceed. When denied, the second
// return value is how long the caller should wait before retrying so the API
// can answer with a Retry-After header.
//
// A Redis error never fails a request: the counter falls back to the
// process-local window and the first error is logged once.
func (l *rateLimiter) allow(key string, limit int, window time.Duration) (bool, time.Duration) {
	if l.redis != nil && time.Now().UnixNano() >= l.skipUntil.Load() {
		allowed, retry, err := l.redis.Allow(context.Background(), key, limit, window)
		if err == nil {
			return allowed, retry
		}
		l.skipUntil.Store(time.Now().Add(redisFallbackCooldown).UnixNano())
		l.warnOnce.Do(func() {
			if logger := l.logger.Load(); logger != nil {
				logger.Warn("shared rate limiter unavailable, falling back to in-memory", "error", err)
			}
		})
	}
	allowed, retry, _ := l.memory.Allow(context.Background(), key, limit, window)
	return allowed, retry
}

func (a *App) allowRequest(r *http.Request, bucket string, limit int, window time.Duration) (bool, time.Duration) {
	a.limit.setLogger(a.logger)
	return a.limit.allow(bucket+":"+clientAddress(r.RemoteAddr), limit, window)
}

// setRetryAfter advertises the rate-limit window so clients and agents can back
// off deterministically instead of retrying immediately.
func setRetryAfter(w http.ResponseWriter, retry time.Duration) int {
	seconds := int(math.Ceil(retry.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	return seconds
}

func clientAddress(remoteAddr string) string {
	if host, _, err := net.SplitHostPort(remoteAddr); err == nil {
		return host
	}
	return strings.Trim(remoteAddr, "[]")
}

func constantTimeEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	var diff byte
	for i := range a {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}

func (a *App) logError(r *http.Request, message string, err error) {
	a.logger.Error(message, "request_id", middleware.GetReqID(r.Context()), "error", err)
}

// parsePagination validates limit/offset query parameters for list endpoints.
// Invalid values are rejected instead of silently clamped so API clients and
// agents get deterministic behavior.
func parsePagination(r *http.Request, defaultLimit, maxLimit int) (limit, offset int, err error) {
	query := r.URL.Query()
	limit = defaultLimit
	if value := strings.TrimSpace(query.Get("limit")); value != "" {
		parsed, parseErr := strconv.Atoi(value)
		if parseErr != nil || parsed < 1 || parsed > maxLimit {
			return 0, 0, errors.New("invalid limit")
		}
		limit = parsed
	}
	if value := strings.TrimSpace(query.Get("offset")); value != "" {
		parsed, parseErr := strconv.Atoi(value)
		if parseErr != nil || parsed < 0 {
			return 0, 0, errors.New("invalid offset")
		}
		offset = parsed
	}
	return limit, offset, nil
}
