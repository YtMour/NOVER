package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func TestValidWebhookURL(t *testing.T) {
	cases := []struct {
		name        string
		raw         string
		environment string
		want        bool
	}{
		{"https public", "https://hooks.example.com/nover", "production", true},
		{"https with port", "https://hooks.example.com:8443/nover", "production", true},
		{"http rejected in production", "http://hooks.example.com/nover", "production", false},
		{"http loopback development", "http://127.0.0.1:9000/hook", "development", true},
		{"http localhost development", "http://localhost:9000/hook", "development", true},
		{"http loopback production", "http://127.0.0.1:9000/hook", "production", false},
		{"ftp rejected", "ftp://hooks.example.com/x", "development", false},
		{"missing host", "https:///x", "development", false},
		{"empty", "", "development", false},
		{"relative", "/hooks", "development", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := validWebhookURL(tc.raw, tc.environment); got != tc.want {
				t.Fatalf("validWebhookURL(%q,%q)=%v want %v", tc.raw, tc.environment, got, tc.want)
			}
		})
	}
}

func TestWebhookEndpointInputNormalizeAndValid(t *testing.T) {
	input := webhookEndpointInput{
		Name:        "  Billing  ",
		URL:         " https://hooks.example.com/x ",
		Events:      []string{"refund.applied", "TICKET.REPLIED", "refund.applied", " "},
		Description: "  main receiver ",
	}
	input.normalize()
	if input.Name != "Billing" || input.URL != "https://hooks.example.com/x" || input.Description != "main receiver" {
		t.Fatalf("normalize did not trim: %+v", input)
	}
	if len(input.Events) != 2 || input.Events[0] != "refund.applied" || input.Events[1] != "ticket.replied" {
		t.Fatalf("events normalized = %v", input.Events)
	}
	if !input.valid("development") {
		t.Fatal("valid normalized input was rejected")
	}
	input.Events = []string{"refund.applied", "unknown.event"}
	input.normalize()
	if len(input.Events) != 0 || input.valid("development") {
		t.Fatalf("unsupported event should invalidate input, got %v", input.Events)
	}
}

func TestWebhookSignature(t *testing.T) {
	body := []byte(`{"id":"d1","event":"refund.applied"}`)
	got := webhookSignature([]byte("secret"), "1700000000", body)
	if len(got) != len("sha256=")+64 {
		t.Fatalf("signature %q has unexpected shape", got)
	}
	again := webhookSignature([]byte("secret"), "1700000000", body)
	if got != again {
		t.Fatalf("signature is not deterministic: %q vs %q", got, again)
	}
	if got == webhookSignature([]byte("other"), "1700000000", body) {
		t.Fatal("different secrets produced the same signature")
	}
	if got == webhookSignature([]byte("secret"), "1700000001", body) {
		t.Fatal("different timestamps produced the same signature")
	}
}

func TestWebhookPayloadBody(t *testing.T) {
	created := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	body, err := webhookPayloadBody("d1", "refund.applied", created, map[string]any{"code_id": "c1"})
	if err != nil {
		t.Fatalf("encode payload: %v", err)
	}
	want := `{"created_at":"2026-11-30T12:00:00Z","data":{"code_id":"c1"},"event":"refund.applied","id":"d1"}`
	if string(body) != want {
		t.Fatalf("payload = %s want %s", body, want)
	}
}

func TestTruncateWebhookError(t *testing.T) {
	short := "connection refused"
	if got := truncateWebhookError(short); got != short {
		t.Fatalf("short error changed: %q", got)
	}
	long := make([]rune, webhookLastErrorMax+50)
	for i := range long {
		long[i] = 'é'
	}
	if got := truncateWebhookError(string(long)); len([]rune(got)) != webhookLastErrorMax {
		t.Fatalf("truncated rune length = %d", len([]rune(got)))
	}
}

func TestWebhookRetryDelays(t *testing.T) {
	want := []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute, time.Hour, 6 * time.Hour}
	if len(webhookRetryDelays) < webhookMaxAttempts-1 {
		t.Fatalf("retry table covers %d attempts, need %d", len(webhookRetryDelays), webhookMaxAttempts-1)
	}
	for i := range want {
		if webhookRetryDelays[i] != want[i] {
			t.Fatalf("retry delay %d = %v want %v", i, webhookRetryDelays[i], want[i])
		}
	}
}

func TestWebhookIPAllowed(t *testing.T) {
	cases := []struct {
		ip          string
		environment string
		want        bool
	}{
		{"127.0.0.1", "development", true},
		{"127.0.0.1", "production", false},
		{"::1", "development", true},
		{"::1", "production", false},
		{"10.1.2.3", "development", false},
		{"172.16.0.1", "production", false},
		{"192.168.0.10", "production", false},
		{"169.254.169.254", "development", false},
		{"100.64.0.1", "production", false},
		{"198.18.0.5", "production", false},
		{"198.18.0.5", "development", true},
		{"0.0.0.0", "development", false},
		{"fd00::1", "production", false},
		{"8.8.8.8", "production", true},
		{"1.1.1.1", "development", true},
	}
	for _, tc := range cases {
		if got := webhookIPAllowed(net.ParseIP(tc.ip), tc.environment); got != tc.want {
			t.Errorf("webhookIPAllowed(%s, %s) = %v want %v", tc.ip, tc.environment, got, tc.want)
		}
	}
}

func TestWebhookBulkReplayInputStatuses(t *testing.T) {
	cases := []struct {
		name       string
		input      webhookBulkReplayInput
		wantOK     bool
		wantStates []string
		wantTarget string
	}{
		{"empty means failed and dead", webhookBulkReplayInput{EndpointID: " e1 ", Status: ""}, true, []string{"FAILED", "DEAD"}, "e1"},
		{"failed only", webhookBulkReplayInput{Status: " failed "}, true, []string{"FAILED"}, ""},
		{"dead only", webhookBulkReplayInput{Status: "DEAD"}, true, []string{"DEAD"}, ""},
		{"pending rejected", webhookBulkReplayInput{Status: "PENDING"}, false, nil, ""},
		{"delivered rejected", webhookBulkReplayInput{Status: "DELIVERED"}, false, nil, ""},
		{"unknown rejected", webhookBulkReplayInput{Status: "SUCCEEDED"}, false, nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := tc.input
			input.normalize()
			states, ok := input.statuses()
			if ok != tc.wantOK {
				t.Fatalf("statuses(%q) ok = %v want %v", tc.input.Status, ok, tc.wantOK)
			}
			if !tc.wantOK {
				if states != nil {
					t.Fatalf("rejected input produced states %v", states)
				}
				return
			}
			if len(states) != len(tc.wantStates) {
				t.Fatalf("states = %v want %v", states, tc.wantStates)
			}
			for i := range states {
				if states[i] != tc.wantStates[i] {
					t.Fatalf("states = %v want %v", states, tc.wantStates)
				}
				// The bulk UPDATE must never be handed a state outside the two
				// replayable ones.
				if states[i] != "FAILED" && states[i] != "DEAD" {
					t.Fatalf("bulk replay targeted non-replayable status %q", states[i])
				}
			}
			if input.EndpointID != tc.wantTarget {
				t.Fatalf("endpoint id = %q want %q", input.EndpointID, tc.wantTarget)
			}
		})
	}
}

func TestWebhookSuccessRate(t *testing.T) {
	cases := []struct {
		delivered int
		total     int
		want      float64
	}{
		{0, 0, 0},
		{0, 5, 0},
		{5, 5, 100},
		{3, 4, 75},
		{1, 3, 33.33},
		{2, 3, 66.67},
		{4, 7, 57.14},
	}
	for _, tc := range cases {
		if got := webhookSuccessRate(tc.delivered, tc.total); got != tc.want {
			t.Errorf("webhookSuccessRate(%d,%d) = %v want %v", tc.delivered, tc.total, got, tc.want)
		}
	}
}

// TestWebhookStatsPayloadShape pins the JSON contract the console parses: the
// window plus one entry per endpoint with the counters the strip renders.
func TestWebhookStatsPayloadShape(t *testing.T) {
	payload, err := json.Marshal(webhookEndpointStat{
		EndpointID: "e1", Name: "billing", URL: "https://hooks.example.com/x", Enabled: true,
		Total: 4, Delivered: 3, Failed: 1, Dead: 0, Pending: 0, SuccessRate: webhookSuccessRate(3, 4),
	})
	if err != nil {
		t.Fatalf("encode stat: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("decode stat: %v", err)
	}
	for _, key := range []string{"endpoint_id", "name", "url", "enabled", "total", "delivered", "failed", "dead", "pending", "success_rate"} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("stat payload is missing %q: %s", key, payload)
		}
	}
	if decoded["success_rate"] != float64(75) {
		t.Fatalf("success_rate = %v want 75", decoded["success_rate"])
	}
	if webhookStatsWindowHours != 24 || webhookStatsWindow != "24 hours" {
		t.Fatalf("stats window drifted: %d/%q", webhookStatsWindowHours, webhookStatsWindow)
	}
}

// webhookTestRouter mounts the real webhook routes (including the real
// permission middleware) on a bare router. A nil identity leaves the context
// empty, which is what an unsigned request looks like.
func webhookTestRouter(identity *operatorIdentity) (chi.Router, *App) {
	app := testApp()
	router := chi.NewRouter()
	if identity != nil {
		stuffed := *identity
		router.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), operatorContextKey{}, stuffed)))
			})
		})
	}
	app.mountOperatorWebhookRoutes(router)
	return router, app
}

func webhookErrorCode(t *testing.T, body []byte) string {
	t.Helper()
	var payload struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode error body %s: %v", body, err)
	}
	return payload.Code
}

func TestWebhookStatsRouteIsRegisteredPastTheEndpointWildcard(t *testing.T) {
	router, _ := webhookTestRouter(nil)
	for _, path := range []string{"/webhooks/stats", "/webhooks/deliveries", "/webhooks/deliveries/replay-bulk", "/webhooks/deliveries/d1/replay", "/webhooks/w1/test"} {
		if !router.Match(chi.NewRouteContext(), http.MethodGet, path) && !router.Match(chi.NewRouteContext(), http.MethodPost, path) {
			t.Fatalf("route %s is not registered (static routes must win over {webhookID}/{deliveryID})", path)
		}
	}
}

func TestWebhookStatsRequiresSession(t *testing.T) {
	router, _ := webhookTestRouter(nil)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/webhooks/stats"},
		{http.MethodPost, "/webhooks/deliveries/replay-bulk"},
	} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(tc.method, tc.path, strings.NewReader("{}")))
		if recorder.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s status = %d want 401", tc.method, tc.path, recorder.Code)
		}
		if code := webhookErrorCode(t, recorder.Body.Bytes()); code != "operator_auth_required" {
			t.Fatalf("%s %s code = %q want operator_auth_required", tc.method, tc.path, code)
		}
	}
}

func TestWebhookStatsAndBulkReplayRequireWebhookPermissions(t *testing.T) {
	// ANALYST has no webhook.read/webhook.manage, so both new endpoints must be
	// refused before any query runs (the app has a nil pool in these tests).
	analyst := &operatorIdentity{Role: "ANALYST", MembershipStatus: "ACTIVE", TenantID: "t1", Username: "analyst"}
	router, _ := webhookTestRouter(analyst)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/webhooks/stats"},
		{http.MethodPost, "/webhooks/deliveries/replay-bulk"},
	} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(tc.method, tc.path, strings.NewReader("{}")))
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("%s %s status = %d want 403", tc.method, tc.path, recorder.Code)
		}
		if code := webhookErrorCode(t, recorder.Body.Bytes()); code != "operator_permission_required" {
			t.Fatalf("%s %s code = %q want operator_permission_required", tc.method, tc.path, code)
		}
	}
}

// TestWebhookBulkReplayValidatesBeforeTouchingDatabase proves the manage path
// reaches the handler and rejects bad input (and bad JSON) with 400 rather than
// panicking on the nil pool, i.e. validation happens before any query.
func TestWebhookBulkReplayValidatesBeforeTouchingDatabase(t *testing.T) {
	owner := &operatorIdentity{Role: "OWNER", MembershipStatus: "ACTIVE", TenantID: "t1", Username: "owner"}
	router, _ := webhookTestRouter(owner)
	cases := []struct {
		name string
		body string
		code string
	}{
		{"pending status", `{"status":"PENDING"}`, "invalid_webhook"},
		{"delivered status", `{"status":"DELIVERED"}`, "invalid_webhook"},
		{"unknown field", `{"status":"","unsafe":true}`, "invalid_json"},
		{"broken json", `{`, "invalid_json"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/webhooks/deliveries/replay-bulk", strings.NewReader(tc.body))
			router.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("status = %d want 400", recorder.Code)
			}
			if code := webhookErrorCode(t, recorder.Body.Bytes()); code != tc.code {
				t.Fatalf("code = %q want %q", code, tc.code)
			}
		})
	}
}

func TestValidateWebhookTarget(t *testing.T) {
	cases := []struct {
		name        string
		raw         string
		environment string
		wantErr     bool
	}{
		{"loopback allowed in dev", "https://127.0.0.1/hook", "development", false},
		{"loopback rejected in prod", "https://127.0.0.1/hook", "production", true},
		{"ipv6 loopback allowed in dev", "https://[::1]/hook", "development", false},
		{"private ipv4", "https://10.0.0.1/hook", "development", true},
		{"private ipv6", "https://[fd00::1]/hook", "production", true},
		{"link-local metadata", "https://169.254.169.254/latest/meta-data", "development", true},
		{"cgnat", "https://100.64.0.1/hook", "production", true},
		{"public ip", "https://8.8.8.8/hook", "production", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateWebhookTarget(context.Background(), tc.raw, tc.environment)
			if (err != nil) != tc.wantErr {
				t.Fatalf("validateWebhookTarget(%s) err = %v wantErr %v", tc.raw, err, tc.wantErr)
			}
		})
	}
}
