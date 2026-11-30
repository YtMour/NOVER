package api

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestNewDownloadMarkerShape(t *testing.T) {
	secret := []byte("test-access-token-key-0123456789")
	issuedAt := time.Unix(1_700_000_000, 123_456_789)
	marker := newDownloadMarker(secret, "ent-1", "asset-1", "ticket-1", issuedAt)
	if !strings.HasPrefix(marker, downloadMarkerPrefix) {
		t.Fatalf("marker %q does not start with %q", marker, downloadMarkerPrefix)
	}
	if len(marker) != 2+downloadMarkerHexLen {
		t.Fatalf("marker %q length = %d, want %d", marker, len(marker), 2+downloadMarkerHexLen)
	}
	for _, char := range marker[2:] {
		if !strings.ContainsRune("0123456789abcdef", char) {
			t.Fatalf("marker %q contains non-lowercase-hex character %q", marker, char)
		}
	}
}

func TestNewDownloadMarkerIsStable(t *testing.T) {
	secret := []byte("test-access-token-key-0123456789")
	issuedAt := time.Unix(1_700_000_000, 42)
	first := newDownloadMarker(secret, "ent-1", "asset-1", "ticket-1", issuedAt)
	second := newDownloadMarker(secret, "ent-1", "asset-1", "ticket-1", issuedAt)
	if first != second {
		t.Fatalf("marker is not stable: %q != %q", first, second)
	}
}

func TestNewDownloadMarkerDiffersPerTicket(t *testing.T) {
	secret := []byte("test-access-token-key-0123456789")
	issuedAt := time.Unix(1_700_000_000, 42)
	base := newDownloadMarker(secret, "ent-1", "asset-1", "ticket-1", issuedAt)
	candidates := map[string]string{
		"ticket":      newDownloadMarker(secret, "ent-1", "asset-1", "ticket-2", issuedAt),
		"asset":       newDownloadMarker(secret, "ent-1", "asset-2", "ticket-1", issuedAt),
		"entitlement": newDownloadMarker(secret, "ent-2", "asset-1", "ticket-1", issuedAt),
		"nanoseconds": newDownloadMarker(secret, "ent-1", "asset-1", "ticket-1", issuedAt.Add(time.Nanosecond)),
		"secret":      newDownloadMarker([]byte("another-access-token-key-012345"), "ent-1", "asset-1", "ticket-1", issuedAt),
	}
	for name, marker := range candidates {
		if marker == base {
			t.Fatalf("%s changed but marker stayed %q", name, base)
		}
	}
}

func TestNormalizeDownloadMarker(t *testing.T) {
	stored := "NV3f9a2c1b0d4e5f6a7b8c"
	tests := map[string]string{
		stored:                   stored,
		"  " + stored + " ":      stored,
		"nv3f9a2c1b0d4e5f6a7b8c": stored,
		"NV3F9A2C1B0D4E5F6A7B8C": stored,
		"":                       "",
	}
	for input, want := range tests {
		if got := normalizeDownloadMarker(input); got != want {
			t.Fatalf("normalizeDownloadMarker(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestParseDownloadHistoryPaginationBounds(t *testing.T) {
	tests := []struct {
		target    string
		wantLimit int
		wantErr   bool
	}{
		{target: "/api/v1/delivery/downloads", wantLimit: 20},
		{target: "/api/v1/delivery/downloads?limit=1", wantLimit: 1},
		{target: "/api/v1/delivery/downloads?limit=50", wantLimit: 50},
		{target: "/api/v1/delivery/downloads?limit=51", wantErr: true},
		{target: "/api/v1/delivery/downloads?limit=0", wantErr: true},
		{target: "/api/v1/delivery/downloads?limit=abc", wantErr: true},
		{target: "/api/v1/delivery/downloads?offset=-1", wantErr: true},
	}
	for _, test := range tests {
		request := httptest.NewRequest("GET", test.target, nil)
		limit, _, err := parseDownloadHistoryPagination(request)
		if test.wantErr {
			if err == nil {
				t.Fatalf("parseDownloadHistoryPagination(%q) error = nil, want validation error", test.target)
			}
			continue
		}
		if err != nil {
			t.Fatalf("parseDownloadHistoryPagination(%q) error = %v", test.target, err)
		}
		if limit != test.wantLimit {
			t.Fatalf("parseDownloadHistoryPagination(%q) limit = %d, want %d", test.target, limit, test.wantLimit)
		}
	}
}

func TestParseDownloadTraceFilter(t *testing.T) {
	request := httptest.NewRequest("GET", "/api/v1/cp-7f3c/downloads?marker=%20nv3f9a2c1b0d4e5f6a7b8c%20&entitlement_id=%20ent-1%20", nil)
	marker, entitlementID, err := parseDownloadTraceFilter(request)
	if err != nil {
		t.Fatalf("parseDownloadTraceFilter() error = %v", err)
	}
	if marker != "NV3f9a2c1b0d4e5f6a7b8c" {
		t.Fatalf("marker = %q", marker)
	}
	if entitlementID != "ent-1" {
		t.Fatalf("entitlement_id = %q", entitlementID)
	}

	tooLong := httptest.NewRequest("GET", "/api/v1/cp-7f3c/downloads?marker="+strings.Repeat("a", 65), nil)
	if _, _, err := parseDownloadTraceFilter(tooLong); err == nil {
		t.Fatal("overlong marker should be rejected")
	}
}
