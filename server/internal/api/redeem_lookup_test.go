package api

import (
	"strings"
	"testing"
)

// The lookup endpoint must map stored state to a buyer-visible status without
// ever issuing a token outside the ACTIVE case. These cases are pure: they do
// not touch the database, so they pin the contract even when no PostgreSQL is
// available.
func TestClassifyRedeemLookup(t *testing.T) {
	activeEntitlement := redeemLookupEntitlement{Found: true, Status: "ACTIVE"}

	tests := []struct {
		name        string
		codeStatus  string
		codeExpired bool
		entitlement redeemLookupEntitlement
		wantStatus  string
		wantToken   bool
		wantHint    string
	}{
		{
			name:        "assigned code before its redeem window closes",
			codeStatus:  "ASSIGNED",
			entitlement: redeemLookupEntitlement{},
			wantStatus:  "ASSIGNED",
		},
		{
			name:        "assigned code past its redeem window",
			codeStatus:  "ASSIGNED",
			codeExpired: true,
			entitlement: redeemLookupEntitlement{},
			wantStatus:  "EXPIRED",
			wantHint:    "code_expired",
		},
		{
			name:        "redeemed code with a live entitlement issues a token",
			codeStatus:  "REDEEMED",
			entitlement: activeEntitlement,
			wantStatus:  "ACTIVE",
			wantToken:   true,
		},
		{
			name:        "redeemed code keeps its entitlement after the code window closed",
			codeStatus:  "REDEEMED",
			codeExpired: true,
			entitlement: activeEntitlement,
			wantStatus:  "ACTIVE",
			wantToken:   true,
		},
		{
			name:        "redeemed code whose entitlement already ended",
			codeStatus:  "REDEEMED",
			entitlement: redeemLookupEntitlement{Found: true, Status: "ACTIVE", Expired: true},
			wantStatus:  "EXPIRED",
			wantHint:    "entitlement_expired",
		},
		{
			name:        "redeemed code without an entitlement row",
			codeStatus:  "REDEEMED",
			entitlement: redeemLookupEntitlement{},
			wantStatus:  "REVOKED",
			wantHint:    "entitlement_missing",
		},
		{
			name:        "suspended code never issues a token",
			codeStatus:  "SUSPENDED",
			entitlement: activeEntitlement,
			wantStatus:  "SUSPENDED",
			wantHint:    "code_suspended",
		},
		{
			name:        "revoked code never issues a token",
			codeStatus:  "REVOKED",
			entitlement: activeEntitlement,
			wantStatus:  "REVOKED",
			wantHint:    "code_revoked",
		},
		{
			name:        "refunded code never issues a token",
			codeStatus:  "REFUNDED",
			entitlement: redeemLookupEntitlement{Found: true, Status: "REVOKED"},
			wantStatus:  "REFUNDED",
			wantHint:    "code_refunded",
		},
		{
			name:        "expired code never issues a token",
			codeStatus:  "EXPIRED",
			entitlement: activeEntitlement,
			wantStatus:  "EXPIRED",
			wantHint:    "code_expired",
		},
		{
			name:        "suspended entitlement blocks the token",
			codeStatus:  "REDEEMED",
			entitlement: redeemLookupEntitlement{Found: true, Status: "SUSPENDED"},
			wantStatus:  "SUSPENDED",
			wantHint:    "entitlement_suspended",
		},
		{
			name:        "revoked entitlement blocks the token",
			codeStatus:  "REDEEMED",
			entitlement: redeemLookupEntitlement{Found: true, Status: "REVOKED"},
			wantStatus:  "REVOKED",
			wantHint:    "entitlement_revoked",
		},
		{
			name:        "expired entitlement blocks the token",
			codeStatus:  "REDEEMED",
			entitlement: redeemLookupEntitlement{Found: true, Status: "EXPIRED"},
			wantStatus:  "EXPIRED",
			wantHint:    "entitlement_expired",
		},
		{
			name:        "unknown code status fails closed",
			codeStatus:  "SOMETHING_ELSE",
			entitlement: activeEntitlement,
			wantStatus:  "REVOKED",
			wantHint:    "code_unknown",
		},
		{
			name:        "unknown entitlement status fails closed",
			codeStatus:  "REDEEMED",
			entitlement: redeemLookupEntitlement{Found: true, Status: "SOMETHING_ELSE"},
			wantStatus:  "REVOKED",
			wantHint:    "entitlement_unknown",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := classifyRedeemLookup(test.codeStatus, test.codeExpired, test.entitlement)
			if got.Status != test.wantStatus {
				t.Fatalf("status = %q, want %q", got.Status, test.wantStatus)
			}
			if got.IssueToken != test.wantToken {
				t.Fatalf("issue token = %v, want %v", got.IssueToken, test.wantToken)
			}
			if got.Hint != test.wantHint {
				t.Fatalf("hint = %q, want %q", got.Hint, test.wantHint)
			}
			// A token may only ever accompany the ACTIVE status.
			if got.IssueToken && got.Status != "ACTIVE" {
				t.Fatalf("status %q must not issue a token", got.Status)
			}
			if !got.IssueToken && got.Status == "ACTIVE" {
				t.Fatal("ACTIVE status must always issue a token")
			}
		})
	}
}

// redeemCodeHash is the single normalization path shared with POST /redeem, so
// the lookup endpoint must accept and reject exactly the same inputs.
func TestRedeemCodeHashSharedWithRedeem(t *testing.T) {
	secret := []byte("test-redeem-hmac-key-with-32-bytes-min")
	canonical := "NVR-ABCD-EFGH-IJKL-MNOP-QRST-UVWX-YZ"

	tests := []struct {
		name   string
		code   string
		wantOK bool
	}{
		{name: "canonical code", code: canonical, wantOK: true},
		{name: "lowercase code", code: strings.ToLower(canonical), wantOK: true},
		{name: "code without the NVR prefix", code: "ABCD-EFGH-IJKL-MNOP-QRST-UVWX-YZ", wantOK: true},
		{name: "code with surrounding spaces", code: "  " + canonical + "  ", wantOK: true},
		{name: "too short", code: "NVR-ABCD-EFGH", wantOK: false},
		{name: "characters outside the base32 alphabet", code: "NVR-0000-0000-0000-0000-0000-0000-AA", wantOK: false},
		{name: "empty", code: "", wantOK: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			hash, ok := redeemCodeHash(secret, test.code)
			if ok != test.wantOK {
				t.Fatalf("ok = %v, want %v", ok, test.wantOK)
			}
			if !ok {
				if hash != nil {
					t.Fatal("rejected codes must not return a hash")
				}
				return
			}
			if want := hashCode(secret, canonical); string(hash) != string(want) {
				t.Fatal("every accepted spelling must hash to the canonical code")
			}
		})
	}
}

// Rotation is what makes "your old link stops working" true: two issuances for
// the same entitlement must differ, and each returned hash must match its token
// so the delivery endpoint can authenticate it.
func TestRotateAccessTokenInvalidatesPreviousLink(t *testing.T) {
	accessKey := []byte("test-access-token-key-with-32-bytes-min")
	codeHash := hashCode([]byte("test-redeem-hmac-key-with-32-bytes-min"), "NVR-ABCD-EFGH-IJKL-MNOP-QRST-UVWX-YZ")

	first, firstHash, err := rotateAccessToken(accessKey, "entitlement-1", codeHash)
	if err != nil {
		t.Fatal(err)
	}
	second, secondHash, err := rotateAccessToken(accessKey, "entitlement-1", codeHash)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("rotation must issue a different token")
	}
	if string(firstHash) == string(secondHash) {
		t.Fatal("rotation must store a different hash")
	}
	if string(firstHash) != string(hashToken(first)) {
		t.Fatal("stored hash must match the issued token")
	}
	if string(firstHash) == string(hashToken(second)) {
		t.Fatal("the previous token must no longer match the current hash")
	}
	// The deterministic derivation stays available for its own contract, but it
	// must not accidentally equal a rotated token for the same inputs.
	if deterministic := newAccessToken(accessKey, "entitlement-1", codeHash); deterministic == first {
		t.Fatal("rotated token must not equal the deterministic token")
	}
}
