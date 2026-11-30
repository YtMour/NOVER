package redisx

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeServer is an in-process RESP2 server. It parses command arrays and
// answers the handful of commands the client uses, so the tests exercise the
// real wire format without a Redis installation.
type fakeServer struct {
	t      *testing.T
	ln     net.Listener
	mu     sync.Mutex
	values map[string]string
	ttls   map[string]string
	cmds   []string
	mode   string
	conns  int
	closed chan struct{}
	wg     sync.WaitGroup
}

func newFakeServer(t *testing.T) *fakeServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake redis: %v", err)
	}
	server := &fakeServer{
		t:      t,
		ln:     ln,
		values: make(map[string]string),
		ttls:   make(map[string]string),
		closed: make(chan struct{}),
	}
	server.wg.Add(1)
	go server.accept()
	t.Cleanup(server.Close)
	return server
}

func (s *fakeServer) url() string { return "redis://" + s.ln.Addr().String() }

func (s *fakeServer) setMode(mode string) {
	s.mu.Lock()
	s.mode = mode
	s.mu.Unlock()
}

func (s *fakeServer) connections() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conns
}

func (s *fakeServer) commands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.cmds...)
}

func (s *fakeServer) Close() {
	select {
	case <-s.closed:
		return
	default:
		close(s.closed)
	}
	_ = s.ln.Close()
	s.wg.Wait()
}

func (s *fakeServer) accept() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.conns++
		s.mu.Unlock()
		s.wg.Add(1)
		go func(conn net.Conn) {
			defer s.wg.Done()
			defer conn.Close()
			s.handle(conn)
		}(conn)
	}
}

func (s *fakeServer) handle(conn net.Conn) {
	reader := bufio.NewReader(conn)
	for {
		args, err := readRequest(reader)
		if err != nil {
			return
		}
		s.mu.Lock()
		s.cmds = append(s.cmds, strings.Join(args, " "))
		mode := s.mode
		s.mu.Unlock()
		switch mode {
		case "mute":
			// Swallow the command so the client hits its command deadline.
			continue
		case "error":
			if _, err := io.WriteString(conn, "-ERR fake failure\r\n"); err != nil {
				return
			}
			continue
		case "close":
			return
		}
		if _, err := io.WriteString(conn, s.dispatch(args)); err != nil {
			return
		}
		if mode == "close-after-reply" {
			return
		}
	}
}

func (s *fakeServer) dispatch(args []string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch strings.ToUpper(args[0]) {
	case "PING":
		return "+PONG\r\n"
	case "INCR":
		number, _ := strconv.ParseInt(s.values[args[1]], 10, 64)
		number++
		s.values[args[1]] = strconv.FormatInt(number, 10)
		return fmt.Sprintf(":%d\r\n", number)
	case "EXPIRE":
		s.ttls[args[1]] = args[2]
		return ":1\r\n"
	case "TTL":
		if _, ok := s.values[args[1]]; !ok {
			return ":-2\r\n"
		}
		ttl, ok := s.ttls[args[1]]
		if !ok {
			return ":-1\r\n"
		}
		seconds, _ := strconv.Atoi(ttl)
		return fmt.Sprintf(":%d\r\n", seconds)
	case "GET":
		value, ok := s.values[args[1]]
		if !ok {
			return "$-1\r\n"
		}
		return fmt.Sprintf("$%d\r\n%s\r\n", len(value), value)
	case "SETEX":
		s.values[args[1]] = args[3]
		s.ttls[args[1]] = args[2]
		return "+OK\r\n"
	case "DEL":
		removed := 0
		for _, key := range args[1:] {
			if _, ok := s.values[key]; ok {
				removed++
				delete(s.values, key)
				delete(s.ttls, key)
			}
		}
		return fmt.Sprintf(":%d\r\n", removed)
	case "AUTH", "SELECT":
		return "+OK\r\n"
	}
	return "-ERR unknown command\r\n"
}

func readRequest(reader *bufio.Reader) ([]string, error) {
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

func clientFor(t *testing.T, url string) *Client {
	t.Helper()
	cfg, err := ParseURL(url)
	if err != nil {
		t.Fatalf("ParseURL(%q): %v", url, err)
	}
	client := New(cfg)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestParseURL(t *testing.T) {
	tests := []struct {
		name     string
		raw      string
		wantAddr string
		password string
		db       int
		wantErr  bool
	}{
		{name: "host and port", raw: "redis://127.0.0.1:6379", wantAddr: "127.0.0.1:6379"},
		{name: "default port", raw: "redis://localhost", wantAddr: "localhost:6379"},
		{name: "password and database", raw: "redis://:s3cret@redis.internal:6380/3", wantAddr: "redis.internal:6380", password: "s3cret", db: 3},
		{name: "acl user and database zero", raw: "redis://nover:s3cret@localhost:6379/0", wantAddr: "localhost:6379", password: "s3cret"},
		{name: "trailing slash", raw: "redis://localhost:6379/", wantAddr: "localhost:6379"},
		{name: "tls rejected", raw: "rediss://localhost:6379", wantErr: true},
		{name: "wrong scheme", raw: "http://localhost:6379", wantErr: true},
		{name: "empty", raw: "  ", wantErr: true},
		{name: "missing host", raw: "redis:///3", wantErr: true},
		{name: "bad port", raw: "redis://localhost:notaport", wantErr: true},
		{name: "bad database", raw: "redis://localhost:6379/main", wantErr: true},
		{name: "query rejected", raw: "redis://localhost:6379/?timeout=1", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg, err := ParseURL(test.raw)
			if test.wantErr {
				if err == nil {
					t.Fatalf("ParseURL(%q) = %+v, want an error", test.raw, cfg)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseURL(%q): %v", test.raw, err)
			}
			if cfg.Addr != test.wantAddr || cfg.Password != test.password || cfg.DB != test.db {
				t.Fatalf("ParseURL(%q) = %+v, want addr=%s password=%q db=%d", test.raw, cfg, test.wantAddr, test.password, test.db)
			}
			if strings.Contains(fmt.Sprint(cfg), test.password) && test.password != "" {
				t.Fatalf("Config.String() leaked the password: %v", cfg)
			}
		})
	}
}

func TestClientCommandsAgainstFakeServer(t *testing.T) {
	server := newFakeServer(t)
	client := clientFor(t, server.url())
	ctx := context.Background()

	if err := client.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	first, err := client.Incr(ctx, "limit:redeem:192.0.2.10")
	if err != nil || first != 1 {
		t.Fatalf("first Incr = %d, %v; want 1", first, err)
	}
	second, err := client.Incr(ctx, "limit:redeem:192.0.2.10")
	if err != nil || second != 2 {
		t.Fatalf("second Incr = %d, %v; want 2", second, err)
	}
	expired, err := client.Expire(ctx, "limit:redeem:192.0.2.10", 60)
	if err != nil || !expired {
		t.Fatalf("Expire = %v, %v; want true", expired, err)
	}
	ttl, err := client.TTL(ctx, "limit:redeem:192.0.2.10")
	if err != nil || ttl != time.Minute {
		t.Fatalf("TTL = %v, %v; want 1m", ttl, err)
	}
	if err := client.SetEx(ctx, "shared:flag", 90*time.Second, "on"); err != nil {
		t.Fatalf("SetEx: %v", err)
	}
	value, ok, err := client.Get(ctx, "shared:flag")
	if err != nil || !ok || value != "on" {
		t.Fatalf("Get = %q, %v, %v; want on", value, ok, err)
	}
	if _, ok, err := client.Get(ctx, "missing"); err != nil || ok {
		t.Fatalf("Get(missing) ok = %v, err = %v; want false", ok, err)
	}
	if _, err := client.TTL(ctx, "missing"); !errors.Is(err, ErrNoKey) {
		t.Fatalf("TTL(missing) error = %v, want ErrNoKey", err)
	}
	removed, err := client.Del(ctx, "limit:redeem:192.0.2.10", "shared:flag")
	if err != nil || removed != 2 {
		t.Fatalf("Del = %d, %v; want 2", removed, err)
	}
	for _, command := range server.commands() {
		if !strings.Contains(command, "PING") && !strings.HasPrefix(command, "INCR") && !strings.HasPrefix(command, "EXPIRE") &&
			!strings.HasPrefix(command, "TTL") && !strings.HasPrefix(command, "SETEX") && !strings.HasPrefix(command, "GET") &&
			!strings.HasPrefix(command, "DEL") {
			t.Fatalf("unexpected command on the wire: %q", command)
		}
	}
}

func TestClientAuthenticatesAndSelectsDatabase(t *testing.T) {
	server := newFakeServer(t)
	endpoint := strings.TrimPrefix(server.url(), "redis://")
	client := clientFor(t, "redis://:s3cret@"+endpoint+"/4")
	if err := client.Ping(context.Background()); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	commands := server.commands()
	if len(commands) < 3 || commands[0] != "AUTH s3cret" || commands[1] != "SELECT 4" || commands[2] != "PING" {
		t.Fatalf("handshake commands = %q, want AUTH, SELECT, PING", commands)
	}
}

func TestClientReturnsServerErrors(t *testing.T) {
	server := newFakeServer(t)
	server.setMode("error")
	client := clientFor(t, server.url())
	if _, err := client.Incr(context.Background(), "limit:redeem"); err == nil {
		t.Fatal("Incr should surface a server error reply")
	} else {
		var serverErr *ServerError
		if !errors.As(err, &serverErr) {
			t.Fatalf("error = %v, want *ServerError", err)
		}
	}
	if connections := server.connections(); connections != 1 {
		t.Fatalf("server errors must not trigger a reconnect: connections = %d", connections)
	}
}

func TestClientTimesOutOnSilentServer(t *testing.T) {
	server := newFakeServer(t)
	server.setMode("mute")
	client := clientFor(t, server.url())
	started := time.Now()
	_, err := client.Incr(context.Background(), "limit:redeem")
	elapsed := time.Since(started)
	if err == nil {
		t.Fatal("Incr should time out against a silent server")
	}
	if elapsed < CommandTimeout-100*time.Millisecond {
		t.Fatalf("command returned after %v, want at least %v", elapsed, CommandTimeout)
	}
	if elapsed > CommandTimeout+2*time.Second {
		t.Fatalf("command took %v, want roughly %v", elapsed, CommandTimeout)
	}
}

func TestClientRebuildsStaleConnectionOnce(t *testing.T) {
	server := newFakeServer(t)
	// The server drops the socket right after answering, leaving the client
	// with a stale connection for its next command.
	server.setMode("close-after-reply")
	client := clientFor(t, server.url())
	if err := client.Ping(context.Background()); err != nil {
		t.Fatalf("first Ping: %v", err)
	}
	if err := client.Ping(context.Background()); err != nil {
		t.Fatalf("Ping after a dropped connection: %v", err)
	}
	if connections := server.connections(); connections < 2 {
		t.Fatalf("connections = %d, want the client to rebuild the socket", connections)
	}
}

func TestClientErrorsWhenServerUnreachable(t *testing.T) {
	server := newFakeServer(t)
	url := server.url()
	server.Close()
	client := clientFor(t, url)
	if _, err := client.Incr(context.Background(), "limit:redeem"); err == nil {
		t.Fatal("Incr against a closed listener should fail instead of panicking")
	}
}

func TestClientHonorsContextDeadline(t *testing.T) {
	server := newFakeServer(t)
	server.setMode("mute")
	client := clientFor(t, server.url())
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	if _, err := client.Incr(ctx, "limit:redeem"); err == nil {
		t.Fatal("Incr should fail once the context deadline passes")
	}
	if elapsed := time.Since(started); elapsed > CommandTimeout {
		t.Fatalf("context deadline was ignored: command took %v", elapsed)
	}
}

func TestClientRejectsInvalidArguments(t *testing.T) {
	server := newFakeServer(t)
	client := clientFor(t, server.url())
	ctx := context.Background()
	if _, err := client.Expire(ctx, "key", 0); err == nil {
		t.Fatal("Expire with a non-positive TTL should be rejected locally")
	}
	if err := client.SetEx(ctx, "key", 0, "value"); err == nil {
		t.Fatal("SetEx with a non-positive TTL should be rejected locally")
	}
	if _, err := client.Del(ctx); err != nil {
		t.Fatalf("Del without keys = %v, want nil", err)
	}
}
