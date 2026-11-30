package api

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDecodeJSONRejectsUnknownAndTrailingValues(t *testing.T) {
	tests := []struct {
		name string
		body string
		want bool
	}{
		{name: "one object", body: `{"code":"NVR"}`, want: false},
		{name: "unknown field", body: `{"code":"NVR","extra":true}`, want: true},
		{name: "trailing object", body: `{"code":"NVR"} {"again":true}`, want: true},
		{name: "invalid JSON", body: `{`, want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest("POST", "/", strings.NewReader(test.body))
			var input struct {
				Code string `json:"code"`
			}
			gotErr := decodeJSON(recorder, request, &input) != nil
			if gotErr != test.want {
				t.Fatalf("decodeJSON error = %v, want error %v", gotErr, test.want)
			}
		})
	}
}

func TestClientAddressDropsEphemeralPort(t *testing.T) {
	if got := clientAddress("192.0.2.10:53124"); got != "192.0.2.10" {
		t.Fatalf("client address = %q", got)
	}
	if got := clientAddress("[2001:db8::10]:53124"); got != "2001:db8::10" {
		t.Fatalf("IPv6 client address = %q", got)
	}
}

func TestRateLimiterCountsSameHostAcrossPorts(t *testing.T) {
	limiter := newRateLimiter()
	first := clientAddress("192.0.2.10:53124")
	second := clientAddress("192.0.2.10:53125")
	if allowed, _ := limiter.allow("redeem:"+first, 1, time.Minute); !allowed {
		t.Fatal("first request should pass")
	}
	if allowed, _ := limiter.allow("redeem:"+second, 1, time.Minute); allowed {
		t.Fatal("new ephemeral port should share the same host limit")
	}
}

func TestRateLimiterReportsRetryAfter(t *testing.T) {
	limiter := newRateLimiter()
	window := 30 * time.Second
	if allowed, retry := limiter.allow("login:192.0.2.10", 1, window); !allowed || retry != 0 {
		t.Fatalf("first request allowed = %v retry = %v, want true and 0", allowed, retry)
	}
	allowed, retry := limiter.allow("login:192.0.2.10", 1, window)
	if allowed {
		t.Fatal("second request should be rate limited")
	}
	if retry <= 0 || retry > window {
		t.Fatalf("retry = %v, want a value in (0, %v]", retry, window)
	}
}

func TestSetRetryAfterWritesCeilingSeconds(t *testing.T) {
	recorder := httptest.NewRecorder()
	if seconds := setRetryAfter(recorder, 1500*time.Millisecond); seconds != 2 {
		t.Fatalf("seconds = %d, want 2", seconds)
	}
	if got := recorder.Header().Get("Retry-After"); got != "2" {
		t.Fatalf("Retry-After = %q, want 2", got)
	}
}

// TestRateLimiterFallsBackToMemoryWhenRedisIsDown pins the v0.9.0 promise that
// a broken shared backend never breaks the business: the request is still
// counted, just locally.
func TestRateLimiterFallsBackToMemoryWhenRedisIsDown(t *testing.T) {
	limiter := newRateLimiter("redis://127.0.0.1:1")
	if allowed, retry := limiter.allow("redeem:192.0.2.10", 1, time.Minute); !allowed || retry != 0 {
		t.Fatalf("first request allowed = %v retry = %v, want the in-memory fallback to allow it", allowed, retry)
	}
	allowed, retry := limiter.allow("redeem:192.0.2.10", 1, time.Minute)
	if allowed {
		t.Fatal("the fallback must still enforce the limit")
	}
	if retry <= 0 || retry > time.Minute {
		t.Fatalf("retry = %v, want a value in (0, 1m]", retry)
	}
	// An unrelated bucket proves the process-local limiter stayed usable after
	// the Redis failure.
	if allowed, _ := limiter.allow("operator-login:198.51.100.7", 1, time.Minute); !allowed {
		t.Fatal("independent buckets must keep working after a Redis failure")
	}
}

func TestRateLimiterIgnoresMalformedRedisURL(t *testing.T) {
	limiter := newRateLimiter("rediss://127.0.0.1:6379")
	if limiter.redis != nil {
		t.Fatal("a TLS URL must not attach a plaintext Redis backend")
	}
	if allowed, _ := limiter.allow("redeem:192.0.2.10", 2, time.Minute); !allowed {
		t.Fatal("the process-local limiter must work when the URL is unusable")
	}
}

// TestRateLimiterSharesRedisCountersAcrossInstances covers the multi-instance
// story: two limiters with separate clients and separate connections still see
// one counter, so the N+1 request is rejected by the other instance.
func TestRateLimiterSharesRedisCountersAcrossInstances(t *testing.T) {
	server := newFakeRedisServer(t)
	first := newRateLimiter(server.url())
	second := newRateLimiter(server.url())
	window := time.Minute
	for attempt := 1; attempt <= 3; attempt++ {
		if allowed, retry := first.allow("redeem:192.0.2.10", 3, window); !allowed || retry != 0 {
			t.Fatalf("instance A attempt %d: allowed = %v retry = %v", attempt, allowed, retry)
		}
	}
	allowed, retry := second.allow("redeem:192.0.2.10", 3, window)
	if allowed {
		t.Fatal("instance B should deny the fourth request counted by instance A")
	}
	if retry <= 0 || retry > window {
		t.Fatalf("retry = %v, want a value in (0, %v]", retry, window)
	}
	// A different bucket is unaffected.
	if allowed, _ := second.allow("upload:198.51.100.7", 3, window); !allowed {
		t.Fatal("independent buckets must keep their own counter")
	}
}

// fakeRedisServer is an in-process RESP2 server that implements exactly the
// counter commands the shared limiter needs.
type fakeRedisServer struct {
	ln     net.Listener
	mu     sync.Mutex
	counts map[string]int
	ttls   map[string]string
	conns  map[net.Conn]struct{}
	closed chan struct{}
	wg     sync.WaitGroup
}

func newFakeRedisServer(t *testing.T) *fakeRedisServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake redis: %v", err)
	}
	server := &fakeRedisServer{
		ln:     ln,
		counts: make(map[string]int),
		ttls:   make(map[string]string),
		conns:  make(map[net.Conn]struct{}),
		closed: make(chan struct{}),
	}
	server.wg.Add(1)
	go server.accept()
	t.Cleanup(server.Close)
	return server
}

func (s *fakeRedisServer) url() string { return "redis://" + s.ln.Addr().String() }

func (s *fakeRedisServer) Close() {
	select {
	case <-s.closed:
		return
	default:
		close(s.closed)
	}
	_ = s.ln.Close()
	// The limiter keeps its connection open for the life of the process, so the
	// test server has to drop accepted sockets itself before waiting.
	s.mu.Lock()
	for conn := range s.conns {
		_ = conn.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *fakeRedisServer) accept() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.conns[conn] = struct{}{}
		s.mu.Unlock()
		s.wg.Add(1)
		go func(conn net.Conn) {
			defer s.wg.Done()
			defer func() {
				s.mu.Lock()
				delete(s.conns, conn)
				s.mu.Unlock()
				_ = conn.Close()
			}()
			s.handle(conn)
		}(conn)
	}
}

func (s *fakeRedisServer) handle(conn net.Conn) {
	reader := bufio.NewReader(conn)
	for {
		args, err := readRESPCommand(reader)
		if err != nil {
			return
		}
		if _, err := io.WriteString(conn, s.dispatch(args)); err != nil {
			return
		}
	}
}

func (s *fakeRedisServer) dispatch(args []string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch strings.ToUpper(args[0]) {
	case "PING":
		return "+PONG\r\n"
	case "INCR":
		s.counts[args[1]]++
		return fmt.Sprintf(":%d\r\n", s.counts[args[1]])
	case "EXPIRE":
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

func readRESPCommand(reader *bufio.Reader) ([]string, error) {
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
