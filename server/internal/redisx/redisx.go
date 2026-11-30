// Package redisx implements the minimal Redis (RESP2) client that NOVER needs
// for optional shared rate limiting. It deliberately avoids a third-party
// client so the default single-instance deployment keeps its dependency
// footprint unchanged; `REDIS_URL` is the only way in.
//
// The client is intentionally small: a single lazily-created connection, a
// per-command deadline, and one reconnect attempt when a socket turns out to be
// stale. Every failure is returned as an error so callers can fall back; the
// client never panics.
package redisx

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultPort is used when the URL omits an explicit port.
	DefaultPort = "6379"
	// DialTimeout bounds connection establishment.
	DialTimeout = 2 * time.Second
	// CommandTimeout bounds a single request/response round trip.
	CommandTimeout = time.Second
)

var (
	// ErrNoExpiry reports a key that exists but has no expiration set.
	ErrNoExpiry = errors.New("redis: key has no expiry")
	// ErrNoKey reports a missing key.
	ErrNoKey = errors.New("redis: key does not exist")
)

// ServerError is an error reply ("-ERR ...") returned by the server.
type ServerError struct {
	Message string
}

func (e *ServerError) Error() string { return "redis: " + e.Message }

// ProtocolError reports a malformed RESP frame or an unexpected reply type.
type ProtocolError struct {
	Message string
}

func (e *ProtocolError) Error() string { return "redis: protocol error: " + e.Message }

// Config is a parsed Redis connection target.
type Config struct {
	// Addr is host:port of the Redis server.
	Addr string
	// Password is sent with AUTH when non-empty.
	Password string
	// DB is selected with SELECT when non-zero.
	DB int
}

// String redacts the password so configs can be logged safely.
func (c Config) String() string {
	return fmt.Sprintf("redis{addr:%s db:%d auth:%t}", c.Addr, c.DB, c.Password != "")
}

func (c Config) address() string {
	if _, _, err := net.SplitHostPort(c.Addr); err == nil {
		return c.Addr
	}
	return net.JoinHostPort(c.Addr, DefaultPort)
}

// ParseURL accepts `redis://[:password@]host:port[/db]`. TLS (`rediss://`) is
// rejected instead of silently downgraded to plaintext.
func ParseURL(raw string) (Config, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Config{}, errors.New("redis URL is empty")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return Config{}, fmt.Errorf("invalid redis URL: %w", err)
	}
	switch parsed.Scheme {
	case "redis":
	case "rediss":
		return Config{}, errors.New("rediss:// is not supported, use redis://")
	default:
		return Config{}, fmt.Errorf("unsupported redis URL scheme %q, want redis://", parsed.Scheme)
	}
	if parsed.RawQuery != "" {
		return Config{}, errors.New("redis URL must not contain query parameters")
	}
	host := parsed.Hostname()
	if host == "" {
		return Config{}, errors.New("redis URL must include a host")
	}
	port := parsed.Port()
	if port == "" {
		port = DefaultPort
	}
	if parsedPort, err := strconv.Atoi(port); err != nil || parsedPort < 1 || parsedPort > 65535 {
		return Config{}, fmt.Errorf("invalid redis port %q", port)
	}
	cfg := Config{Addr: net.JoinHostPort(host, port)}
	if parsed.User != nil {
		if password, ok := parsed.User.Password(); ok {
			cfg.Password = password
		}
	}
	if path := strings.TrimPrefix(parsed.Path, "/"); path != "" {
		database, err := strconv.Atoi(path)
		if err != nil || database < 0 {
			return Config{}, fmt.Errorf("invalid redis database %q", path)
		}
		cfg.DB = database
	}
	return cfg, nil
}

// Client is a concurrency-safe minimal RESP2 client. Call New and start using
// it; the TCP connection is established on first use and rebuilt once if it
// turns out to be stale.
type Client struct {
	cfg    Config
	mu     sync.Mutex
	conn   net.Conn
	reader *bufio.Reader
}

// New returns a client for cfg. No connection is attempted until the first
// command (or Ping), so a temporarily unreachable server does not block
// construction.
func New(cfg Config) *Client {
	return &Client{cfg: cfg}
}

// Close releases the connection. It is safe to call on a client that never
// connected and safe to call more than once.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closeLocked()
}

// Ping verifies that the server answers.
func (c *Client) Ping(ctx context.Context) error {
	value, err := c.command(ctx, "PING")
	if err != nil {
		return err
	}
	if value.kind != '+' || !strings.EqualFold(value.text, "PONG") {
		return &ProtocolError{Message: fmt.Sprintf("unexpected PING reply %q", value.text)}
	}
	return nil
}

// Incr atomically increments key and returns the new value.
func (c *Client) Incr(ctx context.Context, key string) (int64, error) {
	return c.integer(ctx, "INCR", key)
}

// Expire sets a TTL on key. It reports false when the key does not exist.
func (c *Client) Expire(ctx context.Context, key string, seconds int) (bool, error) {
	if seconds <= 0 {
		return false, fmt.Errorf("redis: expire seconds must be positive, got %d", seconds)
	}
	value, err := c.integer(ctx, "EXPIRE", key, strconv.Itoa(seconds))
	if err != nil {
		return false, err
	}
	return value == 1, nil
}

// TTL returns the remaining lifetime of key. It reports ErrNoKey for a missing
// key and ErrNoExpiry for a key without a TTL.
func (c *Client) TTL(ctx context.Context, key string) (time.Duration, error) {
	value, err := c.integer(ctx, "TTL", key)
	if err != nil {
		return 0, err
	}
	switch {
	case value == -2:
		return 0, ErrNoKey
	case value == -1:
		return 0, ErrNoExpiry
	case value < 0:
		return 0, &ProtocolError{Message: fmt.Sprintf("unexpected TTL reply %d", value)}
	}
	return time.Duration(value) * time.Second, nil
}

// Get returns the value stored at key. The second return value is false when
// the key does not exist.
func (c *Client) Get(ctx context.Context, key string) (string, bool, error) {
	value, err := c.command(ctx, "GET", key)
	if err != nil {
		return "", false, err
	}
	if value.kind != '$' {
		return "", false, &ProtocolError{Message: fmt.Sprintf("unexpected GET reply type %q", string(value.kind))}
	}
	if value.null {
		return "", false, nil
	}
	return value.text, true, nil
}

// SetEx stores value at key with a TTL.
func (c *Client) SetEx(ctx context.Context, key string, ttl time.Duration, value string) error {
	seconds := int((ttl + time.Second - 1) / time.Second)
	if seconds < 1 {
		return fmt.Errorf("redis: SETEX ttl must be at least one second, got %v", ttl)
	}
	response, err := c.command(ctx, "SETEX", key, strconv.Itoa(seconds), value)
	if err != nil {
		return err
	}
	if response.kind != '+' {
		return &ProtocolError{Message: fmt.Sprintf("unexpected SETEX reply type %q", string(response.kind))}
	}
	return nil
}

// Del removes keys and returns how many existed.
func (c *Client) Del(ctx context.Context, keys ...string) (int64, error) {
	if len(keys) == 0 {
		return 0, nil
	}
	args := make([]string, 0, len(keys)+1)
	args = append(args, "DEL")
	args = append(args, keys...)
	return c.integerArgs(ctx, args)
}

func (c *Client) integer(ctx context.Context, name string, args ...string) (int64, error) {
	full := make([]string, 0, len(args)+1)
	full = append(full, name)
	full = append(full, args...)
	return c.integerArgs(ctx, full)
}

func (c *Client) integerArgs(ctx context.Context, args []string) (int64, error) {
	value, err := c.command(ctx, args...)
	if err != nil {
		return 0, err
	}
	if value.kind != ':' {
		return 0, &ProtocolError{Message: fmt.Sprintf("unexpected %s reply type %q", strings.ToUpper(args[0]), string(value.kind))}
	}
	return value.num, nil
}

// command performs one round trip and rebuilds the connection once when the
// socket failed in a way that may be a stale connection. Server error replies
// and protocol errors are never retried, and neither are timeouts: for
// non-idempotent commands such as INCR a timeout may already have been applied
// by the server, and retrying would double count.
func (c *Client) command(ctx context.Context, args ...string) (reply, error) {
	value, err := c.roundTrip(ctx, args)
	if err == nil || !retryable(err) {
		return value, err
	}
	return c.roundTrip(ctx, args)
}

func (c *Client) roundTrip(ctx context.Context, args []string) (reply, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.connectLocked(ctx); err != nil {
		return reply{}, err
	}
	value, err := c.exchangeLocked(ctx, args)
	if err != nil {
		c.closeLocked()
		return reply{}, err
	}
	return value, nil
}

func (c *Client) connectLocked(ctx context.Context) error {
	if c.conn != nil {
		return nil
	}
	dialCtx, cancel := context.WithTimeout(ctx, DialTimeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(dialCtx, "tcp", c.cfg.address())
	if err != nil {
		return fmt.Errorf("redis: dial %s: %w", c.cfg.address(), err)
	}
	c.conn = conn
	c.reader = bufio.NewReader(conn)
	if c.cfg.Password == "" && c.cfg.DB == 0 {
		return nil
	}
	if err := c.handshakeLocked(ctx); err != nil {
		c.closeLocked()
		return err
	}
	return nil
}

func (c *Client) handshakeLocked(ctx context.Context) error {
	if c.cfg.Password != "" {
		if _, err := c.exchangeLocked(ctx, []string{"AUTH", c.cfg.Password}); err != nil {
			return fmt.Errorf("redis: AUTH failed: %w", err)
		}
	}
	if c.cfg.DB != 0 {
		if _, err := c.exchangeLocked(ctx, []string{"SELECT", strconv.Itoa(c.cfg.DB)}); err != nil {
			return fmt.Errorf("redis: SELECT %d failed: %w", c.cfg.DB, err)
		}
	}
	return nil
}

func (c *Client) exchangeLocked(ctx context.Context, args []string) (reply, error) {
	deadline := time.Now().Add(CommandTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := c.conn.SetDeadline(deadline); err != nil {
		return reply{}, fmt.Errorf("redis: set deadline: %w", err)
	}
	if err := writeCommand(c.conn, args); err != nil {
		return reply{}, fmt.Errorf("redis: write: %w", err)
	}
	value, err := readReply(c.reader)
	if err != nil {
		return reply{}, fmt.Errorf("redis: read: %w", err)
	}
	return value, nil
}

func (c *Client) closeLocked() error {
	if c.conn == nil {
		return nil
	}
	err := c.conn.Close()
	c.conn = nil
	c.reader = nil
	return err
}

// retryable reports whether a failure may be fixed by rebuilding the
// connection: transport errors that are not timeouts, plus a clean EOF from a
// peer that dropped an idle socket.
func retryable(err error) bool {
	if err == nil {
		return false
	}
	var serverErr *ServerError
	var protocolErr *ProtocolError
	if errors.As(err, &serverErr) || errors.As(err, &protocolErr) {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return !netErr.Timeout()
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

type reply struct {
	kind  byte
	text  string
	num   int64
	null  bool
	items []reply
}

func writeCommand(writer io.Writer, args []string) error {
	var builder strings.Builder
	fmt.Fprintf(&builder, "*%d\r\n", len(args))
	for _, arg := range args {
		fmt.Fprintf(&builder, "$%d\r\n%s\r\n", len(arg), arg)
	}
	_, err := io.WriteString(writer, builder.String())
	return err
}

func readReply(reader *bufio.Reader) (reply, error) {
	line, err := reader.ReadString('\n')
	if err != nil {
		return reply{}, err
	}
	if len(line) < 3 || !strings.HasSuffix(line, "\r\n") {
		return reply{}, &ProtocolError{Message: "malformed reply header"}
	}
	payload := line[1 : len(line)-2]
	switch line[0] {
	case '+':
		return reply{kind: '+', text: payload}, nil
	case '-':
		return reply{}, &ServerError{Message: payload}
	case ':':
		number, err := strconv.ParseInt(payload, 10, 64)
		if err != nil {
			return reply{}, &ProtocolError{Message: fmt.Sprintf("invalid integer reply %q", payload)}
		}
		return reply{kind: ':', num: number}, nil
	case '$':
		size, err := strconv.Atoi(payload)
		if err != nil {
			return reply{}, &ProtocolError{Message: fmt.Sprintf("invalid bulk length %q", payload)}
		}
		if size == -1 {
			return reply{kind: '$', null: true}, nil
		}
		if size < 0 {
			return reply{}, &ProtocolError{Message: fmt.Sprintf("invalid bulk length %d", size)}
		}
		buffer := make([]byte, size+2)
		if _, err := io.ReadFull(reader, buffer); err != nil {
			return reply{}, err
		}
		if buffer[size] != '\r' || buffer[size+1] != '\n' {
			return reply{}, &ProtocolError{Message: "bulk string is not CRLF terminated"}
		}
		return reply{kind: '$', text: string(buffer[:size])}, nil
	case '*':
		count, err := strconv.Atoi(payload)
		if err != nil {
			return reply{}, &ProtocolError{Message: fmt.Sprintf("invalid array length %q", payload)}
		}
		if count == -1 {
			return reply{kind: '*', null: true}, nil
		}
		if count < 0 {
			return reply{}, &ProtocolError{Message: fmt.Sprintf("invalid array length %d", count)}
		}
		items := make([]reply, 0, count)
		for index := 0; index < count; index++ {
			item, err := readReply(reader)
			if err != nil {
				return reply{}, err
			}
			items = append(items, item)
		}
		return reply{kind: '*', items: items}, nil
	default:
		return reply{}, &ProtocolError{Message: fmt.Sprintf("unknown reply type %q", string(line[0]))}
	}
}
