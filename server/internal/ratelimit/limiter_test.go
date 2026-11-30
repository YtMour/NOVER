package ratelimit

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/YtMour/NOVER/server/internal/redisx"
)

func TestMemoryAllowsUpToLimitThenDenies(t *testing.T) {
	tests := []struct {
		name       string
		limit      int
		window     time.Duration
		attempts   int
		wantDenied bool
	}{
		{name: "limit one", limit: 1, window: time.Minute, attempts: 2, wantDenied: true},
		{name: "limit three", limit: 3, window: time.Minute, attempts: 4, wantDenied: true},
		{name: "under limit", limit: 5, window: time.Minute, attempts: 5},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			limiter := NewMemory()
			for attempt := 1; attempt <= test.attempts; attempt++ {
				allowed, retry, err := limiter.Allow(context.Background(), "redeem:192.0.2.10", test.limit, test.window)
				if err != nil {
					t.Fatalf("attempt %d: %v", attempt, err)
				}
				denied := attempt > test.limit
				if !test.wantDenied {
					denied = false
				}
				if allowed == denied {
					t.Fatalf("attempt %d: allowed = %v, want denied = %v", attempt, allowed, denied)
				}
				if allowed && retry != 0 {
					t.Fatalf("attempt %d: allowed request reported retry = %v", attempt, retry)
				}
				if !allowed && (retry <= 0 || retry > test.window) {
					t.Fatalf("attempt %d: retry = %v, want a value in (0, %v]", attempt, retry, test.window)
				}
			}
		})
	}
}

func TestMemoryResetsAfterWindow(t *testing.T) {
	limiter := NewMemory()
	window := 40 * time.Millisecond
	if allowed, _, err := limiter.Allow(context.Background(), "login:192.0.2.10", 1, window); err != nil || !allowed {
		t.Fatalf("first request allowed = %v, err = %v", allowed, err)
	}
	if allowed, _, _ := limiter.Allow(context.Background(), "login:192.0.2.10", 1, window); allowed {
		t.Fatal("second request inside the window should be denied")
	}
	time.Sleep(window + 20*time.Millisecond)
	if allowed, _, err := limiter.Allow(context.Background(), "login:192.0.2.10", 1, window); err != nil || !allowed {
		t.Fatalf("request after the window allowed = %v, err = %v", allowed, err)
	}
}

func TestMemoryKeepsBucketsIndependent(t *testing.T) {
	limiter := NewMemory()
	for _, key := range []string{"redeem:192.0.2.10", "operator-login:198.51.100.7"} {
		if allowed, _, err := limiter.Allow(context.Background(), key, 1, time.Minute); err != nil || !allowed {
			t.Fatalf("first request for %s allowed = %v, err = %v", key, allowed, err)
		}
	}
	if allowed, _, _ := limiter.Allow(context.Background(), "redeem:192.0.2.10", 1, time.Minute); allowed {
		t.Fatal("the redeem bucket should still be exhausted")
	}
	if allowed, _, _ := limiter.Allow(context.Background(), "operator-login:198.51.100.7", 1, time.Minute); allowed {
		t.Fatal("the login bucket should still be exhausted")
	}
}

func TestRedisSharesCountersAcrossInstances(t *testing.T) {
	server := newFakeRedis(t)
	first := NewRedis(redisx.New(redisx.Config{Addr: server.addr()}))
	defer func() { _ = first.Close() }()
	second := NewRedis(redisx.New(redisx.Config{Addr: server.addr()}))
	defer func() { _ = second.Close() }()
	ctx := context.Background()

	for attempt := 1; attempt <= 3; attempt++ {
		allowed, retry, err := first.Allow(ctx, "redeem:192.0.2.10", 3, time.Minute)
		if err != nil || !allowed || retry != 0 {
			t.Fatalf("instance A attempt %d: allowed = %v retry = %v err = %v", attempt, allowed, retry, err)
		}
	}
	allowed, retry, err := second.Allow(ctx, "redeem:192.0.2.10", 3, time.Minute)
	if err != nil {
		t.Fatalf("instance B: %v", err)
	}
	if allowed {
		t.Fatal("instance B should inherit instance A's counter and deny the fourth request")
	}
	if retry <= 0 || retry > time.Minute {
		t.Fatalf("retry = %v, want a value in (0, 1m]", retry)
	}
	if count := server.count("redeem:192.0.2.10"); count != 4 {
		t.Fatalf("shared counter = %d, want 4 (INCR ran on every attempt)", count)
	}
	// The window TTL is set exactly once, when the counter is created.
	if expires := server.expires("redeem:192.0.2.10"); expires != 1 {
		t.Fatalf("EXPIRE count = %d, want 1", expires)
	}
}

func TestRedisReturnsErrorWhenDisconnected(t *testing.T) {
	server := newFakeRedis(t)
	addr := server.addr()
	server.Close()
	limiter := NewRedis(redisx.New(redisx.Config{Addr: addr}))
	defer func() { _ = limiter.Close() }()
	allowed, _, err := limiter.Allow(context.Background(), "redeem:192.0.2.10", 3, time.Minute)
	if err == nil {
		t.Fatal("Redis failures must surface as errors so the API can fall back")
	}
	if allowed {
		t.Fatal("a failed Redis call must not be reported as allowed")
	}
	if pingErr := limiter.Ping(context.Background()); pingErr == nil {
		t.Fatal("Ping against a closed listener should fail")
	}
}

func TestRedisRejectsNilClientSafely(t *testing.T) {
	var limiter *Redis
	if err := limiter.Ping(context.Background()); err == nil {
		t.Fatal("Ping on a nil Redis limiter should return an error")
	}
	if err := limiter.Close(); err != nil {
		t.Fatalf("Close on a nil Redis limiter = %v, want nil", err)
	}
}

// fakeRedis is a tiny in-process RESP2 server for the counter commands.
type fakeRedis struct {
	ln           net.Listener
	mu           sync.Mutex
	counts       map[string]int
	expireCounts map[string]int
	ttls         map[string]string
	closed       chan struct{}
	wg           sync.WaitGroup
}

func newFakeRedis(t *testing.T) *fakeRedis {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake redis: %v", err)
	}
	server := &fakeRedis{
		ln:           ln,
		counts:       make(map[string]int),
		expireCounts: make(map[string]int),
		ttls:         make(map[string]string),
		closed:       make(chan struct{}),
	}
	server.wg.Add(1)
	go server.accept()
	t.Cleanup(server.Close)
	return server
}

func (s *fakeRedis) addr() string { return s.ln.Addr().String() }

func (s *fakeRedis) count(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts[key]
}

func (s *fakeRedis) expires(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.expireCounts[key]
}

func (s *fakeRedis) Close() {
	select {
	case <-s.closed:
		return
	default:
		close(s.closed)
	}
	_ = s.ln.Close()
	s.wg.Wait()
}

func (s *fakeRedis) accept() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.wg.Add(1)
		go func(conn net.Conn) {
			defer s.wg.Done()
			defer conn.Close()
			s.handle(conn)
		}(conn)
	}
}

func (s *fakeRedis) handle(conn net.Conn) {
	reader := bufio.NewReader(conn)
	for {
		args, err := readCommand(reader)
		if err != nil {
			return
		}
		if _, err := io.WriteString(conn, s.dispatch(args)); err != nil {
			return
		}
	}
}

func (s *fakeRedis) dispatch(args []string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch strings.ToUpper(args[0]) {
	case "PING":
		return "+PONG\r\n"
	case "INCR":
		s.counts[args[1]]++
		return fmt.Sprintf(":%d\r\n", s.counts[args[1]])
	case "EXPIRE":
		s.expireCounts[args[1]]++
		s.ttls[args[1]] = args[2]
		return ":1\r\n"
	case "TTL":
		if _, ok := s.counts[args[1]]; !ok {
			return ":-2\r\n"
		}
		ttl, ok := s.ttls[args[1]]
		if !ok {
			return ":-1\r\n"
		}
		seconds, _ := strconv.Atoi(ttl)
		return fmt.Sprintf(":%d\r\n", seconds)
	case "DEL":
		s.counts[args[1]] = 0
		delete(s.ttls, args[1])
		return ":1\r\n"
	}
	return "-ERR unsupported command\r\n"
}

func readCommand(reader *bufio.Reader) ([]string, error) {
	header, err := reader.ReadString('\n')
	if err != nil {
		return nil, err
	}
	header = strings.TrimSuffix(strings.TrimSuffix(header, "\n"), "\r")
	if !strings.HasPrefix(header, "*") {
		return nil, fmt.Errorf("expected an array header, got %q", header)
	}
	count, err := strconv.Atoi(header[1:])
	if err != nil || count < 0 {
		return nil, fmt.Errorf("invalid array header %q", header)
	}
	args := make([]string, 0, count)
	for index := 0; index < count; index++ {
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if !strings.HasPrefix(line, "$") {
			return nil, fmt.Errorf("expected a bulk header, got %q", line)
		}
		size, err := strconv.Atoi(line[1:])
		if err != nil || size < 0 {
			return nil, fmt.Errorf("invalid bulk header %q", line)
		}
		payload := make([]byte, size+2)
		if _, err := io.ReadFull(reader, payload); err != nil {
			return nil, err
		}
		args = append(args, string(payload[:size]))
	}
	return args, nil
}
