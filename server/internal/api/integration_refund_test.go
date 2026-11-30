//go:build integration

// Integration coverage for the external refund webhook against a real database.
// Run with:
//
//	TEST_DATABASE_URL=postgres://... TEST_STORAGE_DIR=<temp dir> go test -tags=integration ./internal/api
//
// The database must be disposable; the test creates a synthetic product, code
// and webhook events, then removes them.
package api

import (
	"bytes"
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
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestIntegrationRefundWebhookLifecycle(t *testing.T) {
	_, pool, client := newIntegrationServer(t)
	ctx := context.Background()
	suffix := time.Now().UnixNano()

	login := client.login("admin", "admin")
	if login.MFARequired {
		t.Fatal("integration database admin unexpectedly requires MFA; use a disposable database")
	}
	adminToken := login.AccessToken

	// --- product, published release and delivery file ----------------------
	var product struct {
		ID string `json:"id"`
	}
	status := client.requestJSON(http.MethodPost, "/api/v1/cp-7f3c/products", map[string]any{
		"name":           fmt.Sprintf("Refund webhook product %d", suffix),
		"description":    "refund webhook integration product",
		"detail":         "refund webhook integration detail",
		"highlights":     []string{"one"},
		"license_terms":  "integration license",
		"requirements":   "Go and Postgres",
		"support_period": "30 days",
		"update_policy":  "LIFETIME",
		"update_until":   nil,
		"status":         "DRAFT",
	}, adminToken, &product)
	if status != http.StatusCreated {
		t.Fatalf("create product status = %d", status)
	}
	productID := product.ID
	t.Cleanup(func() { cleanupIntegrationProduct(ctx, t, pool, productID) })

	var release struct {
		ID string `json:"id"`
	}
	status = client.requestJSON(http.MethodPost, "/api/v1/cp-7f3c/products/"+productID+"/releases", map[string]string{"version": "1.0.0", "changelog": "initial"}, adminToken, &release)
	if status != http.StatusCreated {
		t.Fatalf("create release status = %d", status)
	}
	uploadIntegrationAsset(t, client, adminToken, productID, release.ID, "release.txt", []byte("refund webhook payload"))
	status = client.requestJSON(http.MethodPost, "/api/v1/cp-7f3c/products/"+productID+"/status", map[string]string{"status": "ACTIVE"}, adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("activate product status = %d", status)
	}
	status = client.requestJSON(http.MethodPost, "/api/v1/cp-7f3c/products/"+productID+"/releases/"+release.ID+"/status", map[string]string{"status": "PUBLISHED"}, adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("publish release status = %d", status)
	}

	orderRef := fmt.Sprintf("EXT-ORDER-%d", suffix)
	var issued struct {
		Codes []string `json:"codes"`
	}
	status = client.requestJSON(http.MethodPost, "/api/v1/cp-7f3c/products/"+productID+"/codes", map[string]any{
		"count": 1, "code_ttl_days": 7, "access_days": 30, "max_downloads": 5, "release_id": release.ID, "external_order_ref": orderRef,
	}, adminToken, &issued)
	if status != http.StatusCreated || len(issued.Codes) != 1 {
		t.Fatalf("issue codes status=%d body=%v", status, issued)
	}
	var redeemed struct {
		AccessToken string `json:"access_token"`
	}
	status = client.requestJSON(http.MethodPost, "/api/v1/redeem", map[string]string{"code": issued.Codes[0]}, "", &redeemed)
	if status != http.StatusCreated || redeemed.AccessToken == "" {
		t.Fatalf("redeem status = %d", status)
	}
	buyerToken := redeemed.AccessToken
	if status, _ := client.request(http.MethodGet, "/api/v1/delivery", nil, buyerToken); status != http.StatusOK {
		t.Fatalf("delivery before refund status = %d, want 200", status)
	}

	// --- webhook plumbing --------------------------------------------------
	cfg := refundWebhookIntegrationConfig(t)
	app := New(pool, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	secret := cfg.RefundWebhookSecret
	base := resolveRefundWebhookBase(t, client.base, app)

	eventApplied := fmt.Sprintf("evt_apply_%d", suffix)
	eventBadSignature := fmt.Sprintf("evt_bad_%d", suffix)
	eventWrongTenant := fmt.Sprintf("evt_tenant_%d", suffix)
	eventUnknownOrder := fmt.Sprintf("evt_unknown_%d", suffix)
	unknownOrderRef := fmt.Sprintf("EXT-MISSING-%d", suffix)
	eventIDs := []string{eventApplied, eventBadSignature, eventWrongTenant, eventUnknownOrder}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM admin_events WHERE action='REFUND_WEBHOOK_APPLIED' AND metadata_json->>'event_id' = ANY($1)`, eventIDs)
		_, _ = pool.Exec(ctx, `DELETE FROM refund_webhook_events WHERE event_id = ANY($1)`, eventIDs)
	})

	// A rejected signature must leave the code untouched.
	badStatus, badBody := postRefundWebhook(t, base, secret, map[string]any{
		"event_id": eventBadSignature, "type": "order.refunded", "order_ref": orderRef,
	}, time.Now(), "forged")
	if badStatus != http.StatusUnauthorized {
		t.Fatalf("forged signature status = %d, want 401 (%s)", badStatus, badBody)
	}
	if code := refundCodeStatus(t, pool, orderRef); code != "REDEEMED" {
		t.Fatalf("code status after forged signature = %q, want REDEEMED", code)
	}

	// An unknown tenant slug must never widen or bypass the match.
	wrongStatus, wrongBody := postRefundWebhook(t, base, secret, map[string]any{
		"event_id": eventWrongTenant, "type": "order.refunded", "order_ref": orderRef, "tenant_slug": fmt.Sprintf("missing-space-%d", suffix),
	}, time.Now(), "")
	if wrongStatus != http.StatusAccepted || decodeRefundStatus(t, wrongBody) != "ignored" {
		t.Fatalf("unknown tenant status=%d body=%s, want 202 ignored", wrongStatus, wrongBody)
	}
	if code := refundCodeStatus(t, pool, orderRef); code != "REDEEMED" {
		t.Fatalf("code status after ignored delivery = %q, want REDEEMED", code)
	}

	// --- applied refund revokes delivery ----------------------------------
	appliedStatus, appliedBody := postRefundWebhook(t, base, secret, map[string]any{
		"event_id": eventApplied, "type": "order.refunded", "order_ref": orderRef, "reason": "external platform refund",
	}, time.Now(), "")
	if appliedStatus != http.StatusAccepted {
		t.Fatalf("webhook status = %d, want 202 (%s)", appliedStatus, appliedBody)
	}
	var applied struct {
		Status        string `json:"status"`
		RefundedCodes int    `json:"refunded_codes"`
	}
	if err := json.Unmarshal(appliedBody, &applied); err != nil {
		t.Fatalf("decode webhook response: %v (%s)", err, appliedBody)
	}
	if applied.Status != "applied" || applied.RefundedCodes != 1 {
		t.Fatalf("webhook response = %#v, want applied/1", applied)
	}
	if status, _ := client.request(http.MethodGet, "/api/v1/delivery", nil, buyerToken); status != http.StatusUnauthorized {
		t.Fatalf("delivery after refund status = %d, want 401", status)
	}

	var codeStatus, refundSource, refundReason string
	var refundedAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT status, refund_source, refund_reason, refunded_at FROM redeem_codes WHERE external_order_ref=$1`, orderRef).Scan(&codeStatus, &refundSource, &refundReason, &refundedAt); err != nil {
		t.Fatalf("load refunded code: %v", err)
	}
	if codeStatus != "REFUNDED" || refundSource != "WEBHOOK" || refundReason != "external platform refund" || refundedAt == nil {
		t.Fatalf("code after refund status=%q source=%q reason=%q refunded_at=%v", codeStatus, refundSource, refundReason, refundedAt)
	}
	var entitlementStatus string
	if err := pool.QueryRow(ctx, `SELECT e.status FROM entitlements e JOIN redeem_codes rc ON rc.entitlement_id=e.id WHERE rc.external_order_ref=$1`, orderRef).Scan(&entitlementStatus); err != nil {
		t.Fatalf("load entitlement: %v", err)
	}
	if entitlementStatus != "REVOKED" {
		t.Fatalf("entitlement status = %q, want REVOKED", entitlementStatus)
	}
	var ledgerStatus string
	var ledgerCodes int
	var ledgerPayloadEventID string
	if err := pool.QueryRow(ctx, `SELECT status, refunded_codes, payload_json->>'event_id' FROM refund_webhook_events WHERE event_id=$1`, eventApplied).Scan(&ledgerStatus, &ledgerCodes, &ledgerPayloadEventID); err != nil {
		t.Fatalf("load webhook ledger: %v", err)
	}
	if ledgerStatus != "APPLIED" || ledgerCodes != 1 {
		t.Fatalf("ledger after apply status=%q codes=%d, want APPLIED/1", ledgerStatus, ledgerCodes)
	}
	if ledgerPayloadEventID != eventApplied {
		t.Fatalf("ledger payload_json->>'event_id' = %q, want %q", ledgerPayloadEventID, eventApplied)
	}
	var auditCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM admin_events WHERE action='REFUND_WEBHOOK_APPLIED' AND metadata_json->>'order_ref'=$1`, orderRef).Scan(&auditCount); err != nil {
		t.Fatalf("count refund audit: %v", err)
	}
	if auditCount == 0 {
		t.Fatal("refund webhook did not write the REFUND_WEBHOOK_APPLIED audit event")
	}

	// The activity feed exposes the refund provenance for the console.
	var activity struct {
		Items []struct {
			ExternalOrderRef string     `json:"external_order_ref"`
			RefundSource     string     `json:"refund_source"`
			RefundReason     string     `json:"refund_reason"`
			RefundedAt       *time.Time `json:"refunded_at"`
		} `json:"items"`
	}
	status = client.requestJSON(http.MethodGet, "/api/v1/cp-7f3c/activity?limit=100", nil, adminToken, &activity)
	if status != http.StatusOK {
		t.Fatalf("activity status = %d", status)
	}
	foundProvenance := false
	for _, item := range activity.Items {
		if item.ExternalOrderRef == orderRef {
			foundProvenance = item.RefundSource == "WEBHOOK" && item.RefundedAt != nil
		}
	}
	if !foundProvenance {
		t.Fatal("activity feed did not expose the webhook refund provenance")
	}

	// --- replayed event id is idempotent ----------------------------------
	replayStatus, replayBody := postRefundWebhook(t, base, secret, map[string]any{
		"event_id": eventApplied, "type": "order.refunded", "order_ref": orderRef, "reason": "external platform refund",
	}, time.Now(), "")
	if replayStatus != http.StatusOK || decodeRefundStatus(t, replayBody) != "duplicate" {
		t.Fatalf("replay status=%d body=%s, want 200 duplicate", replayStatus, replayBody)
	}
	var ledgerRows int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM refund_webhook_events WHERE event_id=$1`, eventApplied).Scan(&ledgerRows); err != nil {
		t.Fatalf("count ledger rows: %v", err)
	}
	if ledgerRows != 1 {
		t.Fatalf("ledger rows for replayed event = %d, want 1", ledgerRows)
	}

	// --- unknown order reference is recorded and ignored ------------------
	unknownStatus, unknownBody := postRefundWebhook(t, base, secret, map[string]any{
		"event_id": eventUnknownOrder, "type": "order.refunded", "order_ref": unknownOrderRef,
	}, time.Now(), "")
	if unknownStatus != http.StatusAccepted || decodeRefundStatus(t, unknownBody) != "ignored" {
		t.Fatalf("unknown order status=%d body=%s, want 202 ignored", unknownStatus, unknownBody)
	}
	if err := pool.QueryRow(ctx, `SELECT status FROM refund_webhook_events WHERE event_id=$1`, eventUnknownOrder).Scan(&ledgerStatus); err != nil {
		t.Fatalf("load ignored ledger row: %v", err)
	}
	if ledgerStatus != "IGNORED" {
		t.Fatalf("ignored ledger status = %q, want IGNORED", ledgerStatus)
	}
}

// TestIntegrationManualRefundProvenance keeps the console refund path in sync
// with the webhook path: both must record how and why a code was refunded.
func TestIntegrationManualRefundProvenance(t *testing.T) {
	_, pool, client := newIntegrationServer(t)
	ctx := context.Background()
	suffix := time.Now().UnixNano()

	login := client.login("admin", "admin")
	if login.MFARequired {
		t.Fatal("integration database admin unexpectedly requires MFA; use a disposable database")
	}
	adminToken := login.AccessToken

	var product struct {
		ID string `json:"id"`
	}
	status := client.requestJSON(http.MethodPost, "/api/v1/cp-7f3c/products", map[string]any{
		"name":           fmt.Sprintf("Manual refund product %d", suffix),
		"description":    "manual refund integration product",
		"detail":         "manual refund integration detail",
		"highlights":     []string{"one"},
		"license_terms":  "integration license",
		"requirements":   "Go and Postgres",
		"support_period": "30 days",
		"update_policy":  "LIFETIME",
		"update_until":   nil,
		"status":         "DRAFT",
	}, adminToken, &product)
	if status != http.StatusCreated {
		t.Fatalf("create product status = %d", status)
	}
	productID := product.ID
	t.Cleanup(func() { cleanupIntegrationProduct(ctx, t, pool, productID) })

	var release struct {
		ID string `json:"id"`
	}
	status = client.requestJSON(http.MethodPost, "/api/v1/cp-7f3c/products/"+productID+"/releases", map[string]string{"version": "1.0.0", "changelog": "initial"}, adminToken, &release)
	if status != http.StatusCreated {
		t.Fatalf("create release status = %d", status)
	}
	uploadIntegrationAsset(t, client, adminToken, productID, release.ID, "release.txt", []byte("manual refund payload"))
	status = client.requestJSON(http.MethodPost, "/api/v1/cp-7f3c/products/"+productID+"/status", map[string]string{"status": "ACTIVE"}, adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("activate product status = %d", status)
	}
	status = client.requestJSON(http.MethodPost, "/api/v1/cp-7f3c/products/"+productID+"/releases/"+release.ID+"/status", map[string]string{"status": "PUBLISHED"}, adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("publish release status = %d", status)
	}

	orderRef := fmt.Sprintf("EXT-MANUAL-%d", suffix)
	var issued struct {
		Codes []string `json:"codes"`
	}
	status = client.requestJSON(http.MethodPost, "/api/v1/cp-7f3c/products/"+productID+"/codes", map[string]any{
		"count": 1, "code_ttl_days": 7, "access_days": 30, "max_downloads": 5, "release_id": release.ID, "external_order_ref": orderRef,
	}, adminToken, &issued)
	if status != http.StatusCreated || len(issued.Codes) != 1 {
		t.Fatalf("issue codes status=%d body=%v", status, issued)
	}
	var redeemed struct {
		AccessToken string `json:"access_token"`
	}
	status = client.requestJSON(http.MethodPost, "/api/v1/redeem", map[string]string{"code": issued.Codes[0]}, "", &redeemed)
	if status != http.StatusCreated || redeemed.AccessToken == "" {
		t.Fatalf("redeem status = %d", status)
	}

	var activity struct {
		Items []struct {
			CodeID           string `json:"code_id"`
			ExternalOrderRef string `json:"external_order_ref"`
			RefundSource     string `json:"refund_source"`
		} `json:"items"`
	}
	status = client.requestJSON(http.MethodGet, "/api/v1/cp-7f3c/activity?limit=100", nil, adminToken, &activity)
	if status != http.StatusOK {
		t.Fatalf("activity status = %d", status)
	}
	codeID := ""
	for _, item := range activity.Items {
		if item.ExternalOrderRef == orderRef {
			codeID = item.CodeID
			if item.RefundSource != "" {
				t.Fatalf("fresh code refund_source = %q, want empty", item.RefundSource)
			}
		}
	}
	if codeID == "" {
		t.Fatal("activity did not include the manual refund code")
	}
	status = client.requestJSON(http.MethodPost, "/api/v1/cp-7f3c/codes/"+codeID+"/action", map[string]string{"action": "REFUND", "reason": "buyer asked for a refund"}, adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("manual refund status = %d", status)
	}
	var refundSource, refundReason string
	var refundedAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT refund_source, refund_reason, refunded_at FROM redeem_codes WHERE id=$1`, codeID).Scan(&refundSource, &refundReason, &refundedAt); err != nil {
		t.Fatalf("load manually refunded code: %v", err)
	}
	if refundSource != "MANUAL" || refundReason != "buyer asked for a refund" || refundedAt == nil {
		t.Fatalf("manual refund source=%q reason=%q refunded_at=%v", refundSource, refundReason, refundedAt)
	}
	if status, _ := client.request(http.MethodGet, "/api/v1/delivery", nil, redeemed.AccessToken); status != http.StatusUnauthorized {
		t.Fatalf("delivery after manual refund status = %d, want 401", status)
	}
}

// refundWebhookIntegrationConfig mirrors the shared integration config and
// enables the webhook, which the default helper deliberately leaves off.
func refundWebhookIntegrationConfig(t *testing.T) config.Config {
	t.Helper()
	storageDir := os.Getenv("TEST_STORAGE_DIR")
	if storageDir == "" {
		storageDir = t.TempDir()
	}
	return config.Config{
		Environment:         "development",
		DatabaseURL:         os.Getenv("TEST_DATABASE_URL"),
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
}

// resolveRefundWebhookBase prefers the real application router so the test also
// proves the route is mounted. Until the Lead mounts it (and the shared
// integration config carries the secret), a router that only exposes the refund
// handler provides the endpoint coverage.
func resolveRefundWebhookBase(t *testing.T, mainBase string, app *App) string {
	t.Helper()
	probe, err := http.NewRequest(http.MethodPost, mainBase+"/api/v1/integrations/refunds", bytes.NewReader(nil))
	if err != nil {
		t.Fatalf("build probe request: %v", err)
	}
	response, err := http.DefaultClient.Do(probe)
	if err != nil {
		t.Fatalf("probe refund endpoint: %v", err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized {
		return mainBase
	}
	server := httptest.NewServer(refundWebhookOnlyHandler(app))
	t.Cleanup(server.Close)
	return server.URL
}

func refundWebhookOnlyHandler(app *App) http.Handler {
	router := chi.NewRouter()
	router.Route("/api/v1", func(r chi.Router) {
		app.mountRefundWebhookRoutes(r)
	})
	return router
}

// postRefundWebhook signs and delivers one event. A non-empty signatureOverride
// replaces the signature to cover the rejected-delivery path.
func postRefundWebhook(t *testing.T, base string, secret []byte, payload map[string]any, now time.Time, signatureOverride string) (int, []byte) {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal webhook payload: %v", err)
	}
	timestamp := now.Unix()
	signature := refundWebhookSignature(secret, timestamp, body)
	if signatureOverride != "" {
		signature = signatureOverride + fmt.Sprintf("%0*d", 64-len(signatureOverride), 0)
	}
	request, err := http.NewRequest(http.MethodPost, base+"/api/v1/integrations/refunds", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build webhook request: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(refundWebhookSignatureHeader, fmt.Sprintf("t=%d,v1=%s", timestamp, signature))
	if eventID, ok := payload["event_id"].(string); ok {
		request.Header.Set(refundWebhookEventHeader, eventID)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("deliver webhook: %v", err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read webhook response: %v", err)
	}
	return response.StatusCode, responseBody
}

func decodeRefundStatus(t *testing.T, body []byte) string {
	t.Helper()
	var payload struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode webhook status: %v (%s)", err, body)
	}
	return payload.Status
}

func refundCodeStatus(t *testing.T, pool *pgxpool.Pool, orderRef string) string {
	t.Helper()
	var status string
	if err := pool.QueryRow(context.Background(), `SELECT status FROM redeem_codes WHERE external_order_ref=$1`, orderRef).Scan(&status); err != nil {
		t.Fatalf("load code status: %v", err)
	}
	return status
}
