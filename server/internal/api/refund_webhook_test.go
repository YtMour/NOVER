package api

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/YtMour/NOVER/server/internal/config"
)

func refundWebhookTestApp(secret []byte) *App {
	return &App{
		cfg:    config.Config{RefundWebhookSecret: secret},
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		limit:  newRateLimiter(),
	}
}

// signedRefundWebhookRequest builds a request exactly the way the external
// platform does: the signature covers "<unix>.<raw body>".
func signedRefundWebhookRequest(t *testing.T, secret []byte, body string, timestamp int64) *http.Request {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/integrations/refunds", strings.NewReader(body))
	request.Header.Set(refundWebhookSignatureHeader, fmt.Sprintf("t=%d,v1=%s", timestamp, refundWebhookSignature(secret, timestamp, []byte(body))))
	return request
}

func refundWebhookBody(t *testing.T, payload map[string]any) string {
	t.Helper()
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return string(encoded)
}

func TestRefundWebhookSignatureRoundTrip(t *testing.T) {
	secret := []byte("test-refund-webhook-secret-with-32-bytes")
	body := []byte(`{"event_id":"evt_1","order_ref":"ORDER-1"}`)
	now := time.Now()
	timestamp := now.Unix()
	header := fmt.Sprintf("t=%d,v1=%s", timestamp, refundWebhookSignature(secret, timestamp, body))
	if code := refundWebhookSignatureError(secret, header, body, now); code != "" {
		t.Fatalf("valid signature rejected with %q", code)
	}
	if code := refundWebhookSignatureError([]byte("another-webhook-secret-with-32-bytes"), header, body, now); code != "invalid_signature" {
		t.Fatalf("foreign secret code = %q, want invalid_signature", code)
	}
	tampered := []byte(`{"event_id":"evt_1","order_ref":"ORDER-2"}`)
	if code := refundWebhookSignatureError(secret, header, tampered, now); code != "invalid_signature" {
		t.Fatalf("tampered body code = %q, want invalid_signature", code)
	}
}

func TestParseRefundWebhookSignature(t *testing.T) {
	validSignature := strings.Repeat("a1", 32)
	tests := []struct {
		name   string
		header string
		want   bool
	}{
		{name: "documented form", header: "t=1730000000,v1=" + validSignature, want: true},
		{name: "whitespace around pairs", header: " t=1730000000 , v1=" + validSignature + " ", want: true},
		{name: "uppercase hex", header: "t=1730000000,v1=" + strings.ToUpper(validSignature), want: true},
		{name: "missing timestamp", header: "v1=" + validSignature, want: false},
		{name: "missing signature", header: "t=1730000000", want: false},
		{name: "non numeric timestamp", header: "t=soon,v1=" + validSignature, want: false},
		{name: "zero timestamp", header: "t=0,v1=" + validSignature, want: false},
		{name: "short signature", header: "t=1730000000,v1=abc", want: false},
		{name: "non hex signature", header: "t=1730000000,v1=" + strings.Repeat("zz", 32), want: false},
		{name: "empty header", header: "", want: false},
		{name: "no separator", header: "t=1730000000", want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, _, got := parseRefundWebhookSignature(test.header)
			if got != test.want {
				t.Fatalf("parse(%q) = %v, want %v", test.header, got, test.want)
			}
		})
	}
}

func TestRefundWebhookTimestampWindow(t *testing.T) {
	secret := []byte("test-refund-webhook-secret-with-32-bytes")
	body := []byte(`{"event_id":"evt_1","order_ref":"ORDER-1"}`)
	now := time.Now()
	tests := []struct {
		name    string
		skew    time.Duration
		wantErr string
	}{
		{name: "current", skew: 0, wantErr: ""},
		{name: "five minutes old", skew: -refundWebhookTolerance, wantErr: ""},
		{name: "five minutes ahead", skew: refundWebhookTolerance, wantErr: ""},
		{name: "just outside the past window", skew: -refundWebhookTolerance - time.Second, wantErr: "webhook_timestamp_invalid"},
		{name: "just outside the future window", skew: refundWebhookTolerance + time.Second, wantErr: "webhook_timestamp_invalid"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			timestamp := now.Add(test.skew).Unix()
			header := fmt.Sprintf("t=%d,v1=%s", timestamp, refundWebhookSignature(secret, timestamp, body))
			if code := refundWebhookSignatureError(secret, header, body, now); code != test.wantErr {
				t.Fatalf("code = %q, want %q", code, test.wantErr)
			}
		})
	}
}

func TestRefundWebhookEndpointValidation(t *testing.T) {
	secret := []byte("test-refund-webhook-secret-with-32-bytes")
	basePayload := map[string]any{
		"event_id":  "evt_valid",
		"type":      "order.refunded",
		"order_ref": "ORDER-1001",
		"reason":    "buyer requested",
	}
	cases := []struct {
		name       string
		secret     []byte
		build      func(t *testing.T) *http.Request
		wantStatus int
		wantCode   string
	}{
		{
			name:   "integration disabled",
			secret: nil,
			build: func(t *testing.T) *http.Request {
				return httptest.NewRequest(http.MethodPost, "/api/v1/integrations/refunds", strings.NewReader("{}"))
			},
			wantStatus: http.StatusNotFound,
			wantCode:   "refund_webhook_disabled",
		},
		{
			name:   "missing signature header",
			secret: secret,
			build: func(t *testing.T) *http.Request {
				return httptest.NewRequest(http.MethodPost, "/api/v1/integrations/refunds", strings.NewReader(refundWebhookBody(t, basePayload)))
			},
			wantStatus: http.StatusUnauthorized,
			wantCode:   "invalid_signature",
		},
		{
			name:   "stale timestamp",
			secret: secret,
			build: func(t *testing.T) *http.Request {
				return signedRefundWebhookRequest(t, secret, refundWebhookBody(t, basePayload), time.Now().Add(-10*time.Minute).Unix())
			},
			wantStatus: http.StatusUnauthorized,
			wantCode:   "webhook_timestamp_invalid",
		},
		{
			name:   "forged signature",
			secret: secret,
			build: func(t *testing.T) *http.Request {
				request := httptest.NewRequest(http.MethodPost, "/api/v1/integrations/refunds", strings.NewReader(refundWebhookBody(t, basePayload)))
				request.Header.Set(refundWebhookSignatureHeader, fmt.Sprintf("t=%d,v1=%s", time.Now().Unix(), strings.Repeat("0", 64)))
				return request
			},
			wantStatus: http.StatusUnauthorized,
			wantCode:   "invalid_signature",
		},
		{
			name:   "body is not JSON",
			secret: secret,
			build: func(t *testing.T) *http.Request {
				return signedRefundWebhookRequest(t, secret, "not-json", time.Now().Unix())
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_webhook_payload",
		},
		{
			name:   "missing event id",
			secret: secret,
			build: func(t *testing.T) *http.Request {
				return signedRefundWebhookRequest(t, secret, refundWebhookBody(t, map[string]any{"order_ref": "ORDER-1001"}), time.Now().Unix())
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_webhook_payload",
		},
		{
			name:   "missing order reference",
			secret: secret,
			build: func(t *testing.T) *http.Request {
				return signedRefundWebhookRequest(t, secret, refundWebhookBody(t, map[string]any{"event_id": "evt_valid"}), time.Now().Unix())
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_webhook_payload",
		},
		{
			name:   "reason too long",
			secret: secret,
			build: func(t *testing.T) *http.Request {
				payload := map[string]any{"event_id": "evt_valid", "order_ref": "ORDER-1001", "reason": strings.Repeat("退", refundWebhookReasonMaxLen+1)}
				return signedRefundWebhookRequest(t, secret, refundWebhookBody(t, payload), time.Now().Unix())
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_webhook_payload",
		},
		{
			name:   "event id header disagrees with body",
			secret: secret,
			build: func(t *testing.T) *http.Request {
				request := signedRefundWebhookRequest(t, secret, refundWebhookBody(t, basePayload), time.Now().Unix())
				request.Header.Set(refundWebhookEventHeader, "evt_other")
				return request
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_webhook_payload",
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			app := refundWebhookTestApp(test.secret)
			recorder := httptest.NewRecorder()
			app.refundWebhook(recorder, test.build(t))
			if recorder.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", recorder.Code, test.wantStatus, recorder.Body.String())
			}
			var payload apiError
			if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
				t.Fatalf("decode error body: %v", err)
			}
			if payload.Code != test.wantCode {
				t.Fatalf("code = %q, want %q", payload.Code, test.wantCode)
			}
		})
	}
}

func TestRefundWebhookAcceptsMatchingEventHeader(t *testing.T) {
	secret := []byte("test-refund-webhook-secret-with-32-bytes")
	body := refundWebhookBody(t, map[string]any{"event_id": "evt_match", "order_ref": "ORDER-1001"})
	request := signedRefundWebhookRequest(t, secret, body, time.Now().Unix())
	request.Header.Set(refundWebhookEventHeader, "evt_match")
	// A valid delivery must pass both authentic checks; this test stops before
	// the database stage, which the integration test covers.
	if code := refundWebhookSignatureError(secret, request.Header.Get(refundWebhookSignatureHeader), []byte(body), time.Now()); code != "" {
		t.Fatalf("signature code = %q", code)
	}
	payload := refundWebhookPayload{EventID: "evt_match", OrderRef: "ORDER-1001"}
	if code := validateRefundWebhookPayload(payload, request.Header.Get(refundWebhookEventHeader)); code != "" {
		t.Fatalf("validation code = %q, want accepted", code)
	}
}

func TestRefundWebhookRateLimitPerIP(t *testing.T) {
	secret := []byte("test-refund-webhook-secret-with-32-bytes")
	app := refundWebhookTestApp(secret)
	statuses := make([]int, 0, refundWebhookRateLimit+1)
	var lastRetry string
	for index := 0; index <= refundWebhookRateLimit; index++ {
		// Invalid JSON keeps every allowed request on the 400 path, so the loop
		// exercises the limiter without touching the database.
		request := signedRefundWebhookRequest(t, secret, "not-json", time.Now().Unix())
		request.RemoteAddr = "192.0.2.55:1234"
		recorder := httptest.NewRecorder()
		app.refundWebhook(recorder, request)
		statuses = append(statuses, recorder.Code)
		lastRetry = recorder.Header().Get("Retry-After")
	}
	for index, status := range statuses[:refundWebhookRateLimit] {
		if status != http.StatusBadRequest {
			t.Fatalf("request %d status = %d, want 400", index+1, status)
		}
	}
	if statuses[refundWebhookRateLimit] != http.StatusTooManyRequests {
		t.Fatalf("request %d status = %d, want 429", refundWebhookRateLimit+1, statuses[refundWebhookRateLimit])
	}
	if lastRetry == "" {
		t.Fatal("rate limited webhook response should advertise Retry-After")
	}
}

func TestRefundWebhookRateLimitIsPerAddress(t *testing.T) {
	secret := []byte("test-refund-webhook-secret-with-32-bytes")
	app := refundWebhookTestApp(secret)
	for index := 0; index < refundWebhookRateLimit; index++ {
		request := signedRefundWebhookRequest(t, secret, "not-json", time.Now().Unix())
		request.RemoteAddr = "192.0.2.56:1234"
		app.refundWebhook(httptest.NewRecorder(), request)
	}
	other := signedRefundWebhookRequest(t, secret, "not-json", time.Now().Unix())
	other.RemoteAddr = "192.0.2.57:1234"
	recorder := httptest.NewRecorder()
	app.refundWebhook(recorder, other)
	if recorder.Code == http.StatusTooManyRequests {
		t.Fatal("another client address should keep its own rate-limit budget")
	}
}
