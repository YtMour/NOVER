package api

import (
	"context"
	"net"
	"testing"
	"time"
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
