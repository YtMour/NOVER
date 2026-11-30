//go:build integration

// v0.8.0 强制 MFA + 租户安全开关的集成覆盖。运行方式：
//
//	TEST_DATABASE_URL=postgres://... TEST_STORAGE_DIR=<临时目录> go test -tags=integration ./internal/api -run TestIntegrationSecuritySettings
//
// 夹具全部是合成租户/账号，结束时清理；默认租户（admin/admin）保持 require_mfa=false，
// 因此既有的 admin/admin 集成测试不受影响。
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/YtMour/NOVER/server/internal/config"
	"github.com/YtMour/NOVER/server/internal/db"
	"github.com/YtMour/NOVER/server/internal/totp"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

const securitySettingsLoginPath = "/api/v1/cp-7f3c/login"

// newTenantSecurityTestServer builds the same handlers the production router
// uses. app.go is owned by the Lead, so the security routes are mounted through
// mountTenantSecurityRoutes here until the Lead wires them into app.go; the
// contract (paths, permissions, status codes) is identical either way.
func newTenantSecurityTestServer(t *testing.T) (*httptest.Server, *pgxpool.Pool, *testClient, *App) {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set; skipping integration test")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	t.Cleanup(pool.Close)
	if _, err := db.Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate test database: %v", err)
	}
	if err := db.EnsureBootstrapIdentity(ctx, pool, "admin", "admin", "Integration Space"); err != nil {
		t.Fatalf("bootstrap identity: %v", err)
	}
	storageDir := os.Getenv("TEST_STORAGE_DIR")
	if storageDir == "" {
		storageDir = t.TempDir()
	}
	if err := os.MkdirAll(storageDir, 0o750); err != nil {
		t.Fatalf("create test storage dir: %v", err)
	}
	cfg := config.Config{
		Environment:         "development",
		DatabaseURL:         databaseURL,
		AdminUsername:       "admin",
		AdminPassword:       "admin",
		OperatorTokenKey:    []byte("integration-operator-token-key-0123456789"),
		RedeemHMACKey:       []byte("integration-redeem-hmac-key-0123456789"),
		AccessTokenKey:      []byte("integration-access-token-key-0123456789"),
		RefundWebhookSecret: []byte("integration-refund-webhook-secret-0123456789"),
		StorageDir:          storageDir,
		MaxUploadBytes:      1 << 20,
		AllowedOrigins:      []string{"http://localhost"},
		OperatorAPIPath:     "cp-7f3c",
		DefaultTenantName:   "Integration Space",
		DownloadTTLSeconds:  300,
	}
	app := New(pool, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))

	operatorPath := "/api/v1/" + cfg.OperatorAPIPath
	router := chi.NewRouter()
	router.Post(operatorPath+"/login", app.operatorLogin)
	router.Post(operatorPath+"/login/mfa", app.operatorLoginMFA)
	router.Route(operatorPath, func(r chi.Router) {
		r.Use(app.requireOperator)
		r.Get("/session", app.operatorSession)
		r.Get("/mfa", app.mfaStatus)
		r.Post("/mfa/setup", app.mfaSetup)
		r.Post("/mfa/enable", app.mfaEnable)
		app.mountTenantSecurityRoutes(r)
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	return server, pool, &testClient{t: t, base: server.URL}, app
}

// requestError returns the status code plus the API error `code`, which is the
// contract the console and smoke scripts assert on.
func (c *testClient) requestError(method, path string, body any, token string) (int, string) {
	c.t.Helper()
	status, payload := c.request(method, path, body, token)
	var failure struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(payload, &failure)
	return status, failure.Code
}

type securitySettingsResponse struct {
	RequireMFA bool `json:"require_mfa"`
	MFAEnabled bool `json:"mfa_enabled"`
}

func (c *testClient) loadTenantSecurity(token string) (int, securitySettingsResponse) {
	c.t.Helper()
	var settings securitySettingsResponse
	status := c.requestJSON(http.MethodGet, "/api/v1/cp-7f3c/security", nil, token, &settings)
	return status, settings
}

// enrollMFA walks the real two-step enrolment so the test never writes MFA
// columns by hand when the account can still sign in.
func enrollMFA(t *testing.T, c *testClient, token string) string {
	t.Helper()
	var setup struct {
		Secret string `json:"secret"`
	}
	if status := c.requestJSON(http.MethodPost, "/api/v1/cp-7f3c/mfa/setup", nil, token, &setup); status != http.StatusOK || setup.Secret == "" {
		t.Fatalf("mfa setup status = %d secret = %q", status, setup.Secret)
	}
	code, err := totp.CodeAt(setup.Secret, time.Now())
	if err != nil {
		t.Fatalf("generate totp code: %v", err)
	}
	if status := c.requestJSON(http.MethodPost, "/api/v1/cp-7f3c/mfa/enable", map[string]string{"code": code}, token, nil); status != http.StatusOK {
		t.Fatalf("mfa enable status = %d", status)
	}
	return setup.Secret
}

// loginWithMFA asserts the two-step flow stays unchanged for enrolled users and
// returns the completed session.
func loginWithMFA(t *testing.T, c *testClient, username, password, secret string) integrationLogin {
	t.Helper()
	status, payload := c.request(http.MethodPost, securitySettingsLoginPath, map[string]string{"username": username, "password": password}, "")
	if status != http.StatusOK {
		t.Fatalf("login %s returned %d: %s", username, status, payload)
	}
	var challenge integrationLogin
	if err := json.Unmarshal(payload, &challenge); err != nil {
		t.Fatalf("decode login response: %v", err)
	}
	if !challenge.MFARequired || challenge.MfaChallenge == "" {
		t.Fatalf("login for MFA-enabled %s did not return a challenge: %s", username, payload)
	}
	code, err := totp.CodeAt(secret, time.Now())
	if err != nil {
		t.Fatalf("generate totp code: %v", err)
	}
	var success integrationLogin
	if status := c.requestJSON(http.MethodPost, securitySettingsLoginPath+"/mfa", map[string]string{"challenge_token": challenge.MfaChallenge, "code": code}, "", &success); status != http.StatusOK || success.AccessToken == "" {
		t.Fatalf("mfa verification for %s status = %d token = %q", username, status, success.AccessToken)
	}
	return success
}

func createSecurityTenant(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tenantID, name, slug string, requireMFA bool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `INSERT INTO tenants (id, name, slug, status, require_mfa) VALUES ($1,$2,$3,'ACTIVE',$4)`, tenantID, name, slug, requireMFA); err != nil {
		t.Fatalf("create tenant %s: %v", tenantID, err)
	}
}

func createSecurityUser(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tenantID, userID, username, role, platformRole, password string) {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO operator_users (id, username, display_name, password_hash, platform_role) VALUES ($1,$2,$2,$3,NULLIF($4,''))`, userID, username, string(hash), platformRole); err != nil {
		t.Fatalf("create operator user %s: %v", username, err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO tenant_memberships (id, tenant_id, user_id, role) VALUES ($1,$2,$3,$4)`, "membership-"+userID, tenantID, userID, role); err != nil {
		t.Fatalf("create membership for %s: %v", username, err)
	}
}

func cleanupSecurityTenant(t *testing.T, pool *pgxpool.Pool, tenantID string, userIDs ...string) {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []string{
		`DELETE FROM admin_events WHERE tenant_id=$1`,
		`DELETE FROM operator_sessions WHERE tenant_id=$1`,
		`DELETE FROM operator_invitations WHERE tenant_id=$1`,
		`DELETE FROM tenant_memberships WHERE tenant_id=$1`,
	} {
		if _, err := pool.Exec(ctx, statement, tenantID); err != nil {
			t.Logf("cleanup %q: %v", statement, err)
		}
	}
	for _, userID := range userIDs {
		if _, err := pool.Exec(ctx, `DELETE FROM operator_users WHERE id=$1`, userID); err != nil {
			t.Logf("cleanup operator user %s: %v", userID, err)
		}
	}
	if _, err := pool.Exec(ctx, `DELETE FROM tenants WHERE id=$1`, tenantID); err != nil {
		t.Logf("cleanup tenant %s: %v", tenantID, err)
	}
}

func countActiveSessions(t *testing.T, ctx context.Context, pool *pgxpool.Pool, userID string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM operator_sessions WHERE user_id=$1 AND revoked_at IS NULL`, userID).Scan(&count); err != nil {
		t.Fatalf("count sessions for %s: %v", userID, err)
	}
	return count
}

func TestIntegrationSecuritySettings(t *testing.T) {
	_, pool, client, app := newTenantSecurityTestServer(t)
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	password := "security-settings-password-123"

	// --- 租户 B：默认不强制 MFA，用于验证开关、权限与 mfa_required_self ------
	toggleTenantID := "tenant-sec-toggle-" + suffix
	toggleOwnerID := "user-sec-toggle-owner-" + suffix
	toggleOwner := "sec-toggle-owner-" + suffix
	toggleMemberID := "user-sec-toggle-member-" + suffix
	toggleMember := "sec-toggle-member-" + suffix
	createSecurityTenant(t, ctx, pool, toggleTenantID, "Security Toggle Space", "sec-toggle-"+suffix, false)
	createSecurityUser(t, ctx, pool, toggleTenantID, toggleOwnerID, toggleOwner, "OWNER", "PLATFORM_OWNER", password)
	createSecurityUser(t, ctx, pool, toggleTenantID, toggleMemberID, toggleMember, "EDITOR", "", password)
	t.Cleanup(func() { cleanupSecurityTenant(t, pool, toggleTenantID, toggleOwnerID, toggleMemberID) })

	ownerLogin := client.login(toggleOwner, password)
	if ownerLogin.MFARequired || ownerLogin.AccessToken == "" {
		t.Fatalf("owner login should be a single step: %+v", ownerLogin)
	}
	ownerToken := ownerLogin.AccessToken

	status, settings := client.loadTenantSecurity(ownerToken)
	if status != http.StatusOK || settings.RequireMFA || settings.MFAEnabled {
		t.Fatalf("initial security settings status=%d body=%+v, want 200 {false,false}", status, settings)
	}

	// 开启前当前操作者必须已启用 MFA，否则会把自己锁在门外。
	if status, code := client.requestError(http.MethodPut, "/api/v1/cp-7f3c/security", map[string]any{"require_mfa": true}, ownerToken); status != http.StatusConflict || code != "mfa_required_self" {
		t.Fatalf("enable without own MFA status=%d code=%q, want 409 mfa_required_self", status, code)
	}
	// 缺少 require_mfa 不能静默当成「关闭」。
	if status, code := client.requestError(http.MethodPut, "/api/v1/cp-7f3c/security", map[string]any{}, ownerToken); status != http.StatusBadRequest || code != "invalid_security_settings" {
		t.Fatalf("missing require_mfa status=%d code=%q, want 400 invalid_security_settings", status, code)
	}
	if status, code := client.requestError(http.MethodPut, "/api/v1/cp-7f3c/security", map[string]any{"require_mfa": "yes"}, ownerToken); status != http.StatusBadRequest || code != "invalid_json" {
		t.Fatalf("stringly require_mfa status=%d code=%q, want 400 invalid_json", status, code)
	}

	// 没有 settings.read / settings.manage 的租户角色两条路径都必须 403。
	memberLogin := client.login(toggleMember, password)
	memberToken := memberLogin.AccessToken
	if status, code := client.requestError(http.MethodGet, "/api/v1/cp-7f3c/security", nil, memberToken); status != http.StatusForbidden || code != "operator_permission_required" {
		t.Fatalf("editor GET security status=%d code=%q, want 403 operator_permission_required", status, code)
	}
	if status, code := client.requestError(http.MethodPut, "/api/v1/cp-7f3c/security", map[string]any{"require_mfa": true}, memberToken); status != http.StatusForbidden || code != "operator_permission_required" {
		t.Fatalf("editor PUT security status=%d code=%q, want 403 operator_permission_required", status, code)
	}

	// 启用操作者本人的 MFA 后，开关才可打开；已启用的会话不被强制下线。
	ownerSecret := enrollMFA(t, client, ownerToken)
	if status, settings := client.loadTenantSecurity(ownerToken); status != http.StatusOK || !settings.MFAEnabled || settings.RequireMFA {
		t.Fatalf("after enrolment settings status=%d body=%+v, want 200 {false,true}", status, settings)
	}
	if status, settings := client.loadTenantSecurity(ownerToken); status != http.StatusOK || settings.RequireMFA {
		t.Fatalf("tenant switch flipped before PUT: status=%d body=%+v", status, settings)
	}

	// 已启用 MFA 的用户登录流程保持不变：两步挑战。
	ownerReLogin := loginWithMFA(t, client, toggleOwner, password, ownerSecret)
	ownerToken = ownerReLogin.AccessToken

	if status, settings := client.loadTenantSecurity(ownerToken); status != http.StatusOK || settings.RequireMFA || !settings.MFAEnabled {
		t.Fatalf("pre-update settings status=%d body=%+v", status, settings)
	}
	status = client.requestJSON(http.MethodPut, "/api/v1/cp-7f3c/security", map[string]any{"require_mfa": true}, ownerToken, &settings)
	if status != http.StatusOK || !settings.RequireMFA || !settings.MFAEnabled {
		t.Fatalf("enable require_mfa status=%d body=%+v, want 200 {true,true}", status, settings)
	}
	if status, settings := client.loadTenantSecurity(ownerToken); status != http.StatusOK || !settings.RequireMFA || !settings.MFAEnabled {
		t.Fatalf("persisted security settings status=%d body=%+v, want {true,true}", status, settings)
	}

	// 审计：TENANT_SECURITY_UPDATED，metadata 带 require_mfa。
	var auditActor, auditRequireMFA string
	if err := pool.QueryRow(ctx, `SELECT actor, COALESCE(metadata_json->>'require_mfa','') FROM admin_events WHERE tenant_id=$1 AND action='TENANT_SECURITY_UPDATED' ORDER BY created_at DESC LIMIT 1`, toggleTenantID).Scan(&auditActor, &auditRequireMFA); err != nil {
		t.Fatalf("load TENANT_SECURITY_UPDATED audit event: %v", err)
	}
	if auditActor != toggleOwner || auditRequireMFA != "true" {
		t.Fatalf("audit actor=%q require_mfa=%q, want %q/true", auditActor, auditRequireMFA, toggleOwner)
	}

	// 开关打开后，未启用 MFA 的成员登录被拒且不创建会话；密码仍然先校验。
	memberSessionsBefore := countActiveSessions(t, ctx, pool, toggleMemberID)
	if memberSessionsBefore != 1 {
		t.Fatalf("member active sessions before gate = %d, want 1", memberSessionsBefore)
	}
	if status, code := client.requestError(http.MethodPost, securitySettingsLoginPath, map[string]string{"username": toggleMember, "password": "wrong-password"}, ""); status != http.StatusUnauthorized || code != "operator_login_failed" {
		t.Fatalf("wrong password status=%d code=%q, want 401 operator_login_failed", status, code)
	}
	if status, code := client.requestError(http.MethodPost, securitySettingsLoginPath, map[string]string{"username": toggleMember, "password": password}, ""); status != http.StatusForbidden || code != "mfa_enrollment_required" {
		t.Fatalf("unenrolled member login status=%d code=%q, want 403 mfa_enrollment_required", status, code)
	}
	if after := countActiveSessions(t, ctx, pool, toggleMemberID); after != memberSessionsBefore {
		t.Fatalf("blocked login created a session: before=%d after=%d", memberSessionsBefore, after)
	}

	// 关闭开关仍然可用，且老会话照常工作。
	var disabled securitySettingsResponse
	if status := client.requestJSON(http.MethodPut, "/api/v1/cp-7f3c/security", map[string]any{"require_mfa": false}, ownerToken, &disabled); status != http.StatusOK || disabled.RequireMFA {
		t.Fatalf("disable require_mfa status=%d body=%+v", status, disabled)
	}

	// --- 租户 C：直接 SQL 建 require_mfa=true + 无 MFA 用户 -----------------
	lockedTenantID := "tenant-sec-locked-" + suffix
	lockedUserID := "user-sec-locked-" + suffix
	lockedUsername := "sec-locked-" + suffix
	createSecurityTenant(t, ctx, pool, lockedTenantID, "Security Locked Space", "sec-locked-"+suffix, true)
	createSecurityUser(t, ctx, pool, lockedTenantID, lockedUserID, lockedUsername, "ANALYST", "", password)
	t.Cleanup(func() { cleanupSecurityTenant(t, pool, lockedTenantID, lockedUserID) })

	if status, code := client.requestError(http.MethodPost, securitySettingsLoginPath, map[string]string{"username": lockedUsername, "password": password}, ""); status != http.StatusForbidden || code != "mfa_enrollment_required" {
		t.Fatalf("locked tenant login status=%d code=%q, want 403 mfa_enrollment_required", status, code)
	}
	if sessions := countActiveSessions(t, ctx, pool, lockedUserID); sessions != 0 {
		t.Fatalf("locked tenant login created %d sessions, want 0", sessions)
	}

	// 完成 MFA 注册后同一租户可以正常登录（两步挑战），只是没有 settings 权限。
	lockedSecret, err := totp.GenerateSecret()
	if err != nil {
		t.Fatalf("generate totp secret: %v", err)
	}
	encrypted, err := app.encryptMFASecret(lockedSecret)
	if err != nil {
		t.Fatalf("encrypt totp secret: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE operator_users SET mfa_secret=$2, mfa_enabled_at=NOW() WHERE id=$1`, lockedUserID, encrypted); err != nil {
		t.Fatalf("enable mfa for locked user: %v", err)
	}
	lockedLogin := loginWithMFA(t, client, lockedUsername, password, lockedSecret)
	if status, settings := client.loadTenantSecurity(lockedLogin.AccessToken); status != http.StatusForbidden || settings.RequireMFA {
		t.Fatalf("analyst GET security status=%d body=%+v, want 403", status, settings)
	}
	var lockedSession operatorIdentity
	if status := client.requestJSON(http.MethodGet, "/api/v1/cp-7f3c/session", nil, lockedLogin.AccessToken, &lockedSession); status != http.StatusOK || lockedSession.TenantID != lockedTenantID {
		t.Fatalf("locked tenant session status=%d tenant=%q, want 200 %q", status, lockedSession.TenantID, lockedTenantID)
	}

	// --- 默认租户不受影响（admin/admin 集成测试的前提） ---------------------
	var defaultRequireMFA bool
	if err := pool.QueryRow(ctx, `SELECT require_mfa FROM tenants WHERE id='tenant-default'`).Scan(&defaultRequireMFA); err != nil {
		t.Fatalf("load default tenant require_mfa: %v", err)
	}
	if defaultRequireMFA {
		t.Fatal("default tenant must keep require_mfa=false so admin/admin integration tests still sign in")
	}
}
