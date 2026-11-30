package api

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/YtMour/NOVER/server/internal/config"
)

func TestTenantSecurityUpdateNormalize(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		name         string
		body         tenantSecurityUpdate
		want         bool
		wantProvided bool
	}{
		{name: "missing require_mfa is rejected", body: tenantSecurityUpdate{}, want: false, wantProvided: false},
		{name: "explicit false", body: tenantSecurityUpdate{RequireMFA: &no}, want: false, wantProvided: true},
		{name: "explicit true", body: tenantSecurityUpdate{RequireMFA: &yes}, want: true, wantProvided: true},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got, provided := testCase.body.normalize()
			if provided != testCase.wantProvided {
				t.Fatalf("provided = %v, want %v", provided, testCase.wantProvided)
			}
			if provided && got != testCase.want {
				t.Fatalf("require_mfa = %v, want %v", got, testCase.want)
			}
		})
	}
}

func TestTenantSecurityUpdateDecodesStrictBoolean(t *testing.T) {
	var input tenantSecurityUpdate
	if err := json.Unmarshal([]byte(`{"require_mfa":true}`), &input); err != nil {
		t.Fatal(err)
	}
	if value, provided := input.normalize(); !provided || !value {
		t.Fatalf("decoded require_mfa = %v (provided %v), want true", value, provided)
	}
	// A stringly typed body must not be coerced into a policy flip.
	if err := json.Unmarshal([]byte(`{"require_mfa":"true"}`), &input); err == nil {
		t.Fatal("require_mfa given as a string should fail to decode")
	}
}

func TestTenantSecurityBlocksSelf(t *testing.T) {
	cases := []struct {
		name         string
		requireMFA   bool
		selfEnrolled bool
		want         bool
	}{
		// Turning forced MFA on without MFA for oneself would lock the operator
		// out on the next sign-in: that is the only blocked combination.
		{name: "enable without own MFA is blocked", requireMFA: true, selfEnrolled: false, want: true},
		{name: "enable with own MFA is allowed", requireMFA: true, selfEnrolled: true, want: false},
		{name: "disable is always allowed", requireMFA: false, selfEnrolled: false, want: false},
		{name: "disable with own MFA stays allowed", requireMFA: false, selfEnrolled: true, want: false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := tenantSecurityBlocksSelf(testCase.requireMFA, testCase.selfEnrolled); got != testCase.want {
				t.Fatalf("tenantSecurityBlocksSelf(%v, %v) = %v, want %v", testCase.requireMFA, testCase.selfEnrolled, got, testCase.want)
			}
		})
	}
}

func TestTenantSecurityPermissionMapping(t *testing.T) {
	// settings.read / settings.manage are platform-level permissions: a tenant
	// OWNER alone cannot read or flip the tenant security switch.
	tenantOnly := permissionSet(operatorIdentity{Role: "OWNER", MembershipStatus: "ACTIVE"})
	if _, ok := tenantOnly[permissionSettingsRead]; ok {
		t.Fatal("tenant owner should not read platform settings")
	}
	if _, ok := tenantOnly[permissionSettingsManage]; ok {
		t.Fatal("tenant owner should not manage platform settings")
	}
	editor := permissionSet(operatorIdentity{Role: "EDITOR", MembershipStatus: "ACTIVE"})
	if _, ok := editor[permissionSettingsManage]; ok {
		t.Fatal("editor should not manage tenant security")
	}

	platformOwner := permissionSet(operatorIdentity{Role: "OWNER", PlatformRole: "PLATFORM_OWNER", MembershipStatus: "ACTIVE"})
	if _, ok := platformOwner[permissionSettingsRead]; !ok {
		t.Fatal("platform owner should read tenant security")
	}
	if _, ok := platformOwner[permissionSettingsManage]; !ok {
		t.Fatal("platform owner should manage tenant security")
	}

	// Read-only platform roles may see the switch but not flip it.
	auditor := permissionSet(operatorIdentity{Role: "ANALYST", PlatformRole: "PLATFORM_AUDITOR", MembershipStatus: "ACTIVE"})
	if _, ok := auditor[permissionSettingsRead]; !ok {
		t.Fatal("platform auditor should read tenant security")
	}
	if _, ok := auditor[permissionSettingsManage]; ok {
		t.Fatal("platform auditor should not manage tenant security")
	}

	// A pending applicant has no permissions at all, so the endpoints stay 403.
	pending := permissionSet(operatorIdentity{Role: "OWNER", PlatformRole: "PLATFORM_OWNER", MembershipStatus: "PENDING"})
	if _, ok := pending[permissionSettingsRead]; ok {
		t.Fatal("pending membership should not read tenant security")
	}
}

func TestTenantSecuritySettingsJSONContract(t *testing.T) {
	payload, err := json.Marshal(tenantSecuritySettings{RequireMFA: true, MFAEnabled: false})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(payload); got != `{"require_mfa":true,"mfa_enabled":false}` {
		t.Fatalf("tenant security JSON = %s", got)
	}
}

// TestOperatorTokenRotationFallback 覆盖 v0.8.0 的双密钥轮换：旧密钥签发的
// token 在配置 OPERATOR_TOKEN_KEY_PREVIOUS 之后仍可验签，未配置时一律失败；
// token v2 的语义（版本、会话、用户、过期）保持不变。
func TestOperatorTokenRotationFallback(t *testing.T) {
	currentKey := []byte("current-operator-token-key-32-bytes-min")
	previousKey := []byte("previous-operator-token-key-32-bytes-min")
	strangerKey := []byte("stranger-operator-token-key-32-bytes-min")

	oldToken, _, err := newOperatorToken(previousKey, "session-old", "user-old", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	app := &App{cfg: config.Config{OperatorTokenKey: currentKey}}
	if _, ok := app.verifyOperatorAccessToken(oldToken); ok {
		t.Fatal("token signed by the previous key was accepted without a rotation window")
	}

	app.cfg.OperatorTokenPrevious = previousKey
	claims, ok := app.verifyOperatorAccessToken(oldToken)
	if !ok {
		t.Fatal("token signed by the previous key was rejected during the rotation window")
	}
	if claims.Version != 2 || claims.SessionID != "session-old" || claims.UserID != "user-old" {
		t.Fatalf("unexpected claims from the previous key: %#v", claims)
	}

	// 当前密钥仍然优先，并且新签发的 token 不依赖旧密钥。
	newToken, _, err := newOperatorToken(currentKey, "session-new", "user-new", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if claims, ok := app.verifyOperatorAccessToken(newToken); !ok || claims.SessionID != "session-new" {
		t.Fatalf("current-key token rejected: %#v (ok=%v)", claims, ok)
	}

	// 轮换只放宽签名密钥，不放宽过期或未知密钥。
	expired, _, err := newOperatorToken(previousKey, "session-expired", "user-old", -time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := app.verifyOperatorAccessToken(expired); ok {
		t.Fatal("expired token was accepted through the previous key")
	}
	stranger, _, err := newOperatorToken(strangerKey, "session-stranger", "user-stranger", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := app.verifyOperatorAccessToken(stranger); ok {
		t.Fatal("token signed by an unknown key was accepted")
	}
	if _, ok := app.verifyOperatorAccessToken(""); ok {
		t.Fatal("empty token was accepted")
	}
}
