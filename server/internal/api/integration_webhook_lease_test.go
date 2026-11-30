//go:build integration

package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// delayedWebhookReceiver records delivery ids; the optional delay widens the
// window in which a second dispatcher could steal the same row.
type delayedWebhookReceiver struct {
	mu    sync.Mutex
	delay time.Duration
	ids   []string
}

func newDelayedWebhookReceiver(delay time.Duration) (*delayedWebhookReceiver, *httptest.Server) {
	receiver := &delayedWebhookReceiver{delay: delay}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		receiver.mu.Lock()
		receiver.ids = append(receiver.ids, r.Header.Get("X-NOVER-Delivery"))
		delay := receiver.delay
		receiver.mu.Unlock()
		if delay > 0 {
			time.Sleep(delay)
		}
		w.WriteHeader(http.StatusOK)
	}))
	return receiver, server
}

func (r *delayedWebhookReceiver) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.ids...)
}

func webhookTestTenantID(t *testing.T, client *testClient, token string) string {
	t.Helper()
	var session struct {
		TenantID string `json:"tenant_id"`
	}
	if status := client.requestJSON(http.MethodGet, "/api/v1/cp-7f3c/session", nil, token, &session); status != http.StatusOK || session.TenantID == "" {
		t.Fatalf("load session status=%d tenant=%q", status, session.TenantID)
	}
	return session.TenantID
}

// TestIntegrationWebhookDeliveryLease covers F1: a row locked by another worker
// is not stolen, a stale lock is reclaimed, and disabling an endpoint cancels
// queued deliveries instead of sending them.
func TestIntegrationWebhookDeliveryLease(t *testing.T) {
	_, pool, client, app := newTenantSecurityTestServer(t)
	apiServer := httptest.NewServer(app.Handler())
	t.Cleanup(apiServer.Close)
	client.base = apiServer.URL
	ctx := context.Background()
	operatorPath := "/api/v1/cp-7f3c"

	login := client.login("admin", "admin")
	if login.MFARequired {
		t.Fatalf("bootstrap admin unexpectedly requires MFA")
	}
	token := login.AccessToken
	tenantID := webhookTestTenantID(t, client, token)
	receiver, server := newDelayedWebhookReceiver(0)
	t.Cleanup(server.Close)

	created := struct {
		Webhook webhookEndpoint `json:"webhook"`
	}{}
	if status := client.requestJSON(http.MethodPost, operatorPath+"/webhooks", map[string]any{
		"name":   "lease receiver",
		"url":    server.URL,
		"events": []string{"refund.applied"},
	}, token, &created); status != http.StatusCreated {
		t.Fatalf("create webhook status = %d", status)
	}
	endpointID := created.Webhook.ID
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM webhook_endpoints WHERE id=$1`, endpointID) })

	body, err := webhookPayloadBody("lease-body", "refund.applied", time.Now().UTC(), map[string]any{"code_id": "lease"})
	if err != nil {
		t.Fatalf("encode body: %v", err)
	}
	insert := func(id string, lockedAt *time.Time) {
		t.Helper()
		var owner string
		var locked any
		if lockedAt != nil {
			owner = "other-worker"
			locked = *lockedAt
		}
		if _, err := pool.Exec(ctx, `INSERT INTO webhook_deliveries (id, tenant_id, endpoint_id, event, payload, status, locked_at, locked_by)
			VALUES ($1,$2,$3,'refund.applied',$4,'PENDING',$5,NULLIF($6,''))`, id, tenantID, endpointID, body, locked, owner); err != nil {
			t.Fatalf("insert delivery %s: %v", id, err)
		}
		t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM webhook_deliveries WHERE id=$1`, id) })
	}

	// A live lease is respected: another worker owns the row.
	now := time.Now().UTC()
	insert("lease-fenced", &now)
	if _, err := app.processWebhookBatch(ctx, 50); err != nil {
		t.Fatalf("process fenced batch: %v", err)
	}
	var fencedStatus, fencedOwner string
	if err := pool.QueryRow(ctx, `SELECT status, COALESCE(locked_by,'') FROM webhook_deliveries WHERE id='lease-fenced'`).Scan(&fencedStatus, &fencedOwner); err != nil {
		t.Fatalf("reload fenced delivery: %v", err)
	}
	if fencedStatus != "PENDING" || fencedOwner != "other-worker" {
		t.Fatalf("live lease stolen: status=%s owner=%s", fencedStatus, fencedOwner)
	}
	if got := len(receiver.snapshot()); got != 0 {
		t.Fatalf("receiver got %d deliveries for a fenced row, want 0", got)
	}

	// A stale lease is reclaimed and delivered.
	stale := now.Add(-11 * time.Minute)
	insert("lease-stale", &stale)
	if _, err := app.processWebhookBatch(ctx, 50); err != nil {
		t.Fatalf("process stale batch: %v", err)
	}
	var staleStatus string
	if err := pool.QueryRow(ctx, `SELECT status FROM webhook_deliveries WHERE id='lease-stale'`).Scan(&staleStatus); err != nil {
		t.Fatalf("reload stale delivery: %v", err)
	}
	if staleStatus != "DELIVERED" {
		t.Fatalf("stale lease not reclaimed: status=%s", staleStatus)
	}
	if ids := receiver.snapshot(); len(ids) != 1 || ids[0] != "lease-stale" {
		t.Fatalf("stale delivery ids = %v", ids)
	}

	// Disabling the endpoint cancels queued rows.
	insert("lease-disabled", nil)
	if status := client.requestJSON(http.MethodPut, operatorPath+"/webhooks/"+endpointID, map[string]any{
		"name": "lease receiver", "url": server.URL, "events": []string{"refund.applied"}, "enabled": false,
	}, token, nil); status != http.StatusOK {
		t.Fatalf("disable endpoint status = %d", status)
	}
	var disabledStatus, disabledError string
	if err := pool.QueryRow(ctx, `SELECT status, COALESCE(last_error,'') FROM webhook_deliveries WHERE id='lease-disabled'`).Scan(&disabledStatus, &disabledError); err != nil {
		t.Fatalf("reload disabled delivery: %v", err)
	}
	if disabledStatus != "FAILED" || disabledError != "endpoint disabled" {
		t.Fatalf("disable did not cancel pending: status=%s error=%q", disabledStatus, disabledError)
	}
	if _, err := app.processWebhookBatch(ctx, 50); err != nil {
		t.Fatalf("process disabled batch: %v", err)
	}
	if got := len(receiver.snapshot()); got != 1 {
		t.Fatalf("disabled endpoint received %d deliveries, want 1 (the stale one only)", got)
	}

	// Re-enable + replay sends it once.
	if status := client.requestJSON(http.MethodPut, operatorPath+"/webhooks/"+endpointID, map[string]any{
		"name": "lease receiver", "url": server.URL, "events": []string{"refund.applied"}, "enabled": true,
	}, token, nil); status != http.StatusOK {
		t.Fatalf("enable endpoint status = %d", status)
	}
	if status := client.requestJSON(http.MethodPost, operatorPath+"/webhooks/deliveries/lease-disabled/replay", nil, token, nil); status != http.StatusOK {
		t.Fatalf("replay disabled delivery status = %d", status)
	}
	if _, err := app.processWebhookBatch(ctx, 50); err != nil {
		t.Fatalf("process replay batch: %v", err)
	}
	if ids := receiver.snapshot(); len(ids) != 2 || ids[1] != "lease-disabled" {
		t.Fatalf("replay ids = %v", ids)
	}
}

// TestIntegrationWebhookConcurrentDispatch is the regression for the duplicate
// delivery race: two dispatchers running at once must deliver every row once.
func TestIntegrationWebhookConcurrentDispatch(t *testing.T) {
	_, pool, client, app := newTenantSecurityTestServer(t)
	apiServer := httptest.NewServer(app.Handler())
	t.Cleanup(apiServer.Close)
	client.base = apiServer.URL
	ctx := context.Background()
	operatorPath := "/api/v1/cp-7f3c"

	login := client.login("admin", "admin")
	if login.MFARequired {
		t.Fatalf("bootstrap admin unexpectedly requires MFA")
	}
	token := login.AccessToken
	tenantID := webhookTestTenantID(t, client, token)
	receiver, server := newDelayedWebhookReceiver(120 * time.Millisecond)
	t.Cleanup(server.Close)

	created := struct {
		Webhook webhookEndpoint `json:"webhook"`
	}{}
	if status := client.requestJSON(http.MethodPost, operatorPath+"/webhooks", map[string]any{
		"name":   "concurrent receiver",
		"url":    server.URL,
		"events": []string{"refund.applied"},
	}, token, &created); status != http.StatusCreated {
		t.Fatalf("create webhook status = %d", status)
	}
	endpointID := created.Webhook.ID
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM webhook_endpoints WHERE id=$1`, endpointID) })

	ids := []string{"concurrent-1", "concurrent-2", "concurrent-3"}
	for _, id := range ids {
		body, err := webhookPayloadBody(id, "refund.applied", time.Now().UTC(), map[string]any{"code_id": id})
		if err != nil {
			t.Fatalf("encode body %s: %v", id, err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO webhook_deliveries (id, tenant_id, endpoint_id, event, payload, status) VALUES ($1,$2,$3,'refund.applied',$4,'PENDING')`, id, tenantID, endpointID, body); err != nil {
			t.Fatalf("insert delivery %s: %v", id, err)
		}
		t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM webhook_deliveries WHERE id=$1`, id) })
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(slot int) {
			defer wg.Done()
			_, errs[slot] = app.processWebhookBatch(ctx, 10)
		}(i)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatalf("concurrent batch failed: %v", err)
		}
	}

	received := receiver.snapshot()
	if len(received) != len(ids) {
		t.Fatalf("received %d deliveries %v, want %d (duplicate or loss)", len(received), received, len(ids))
	}
	seen := map[string]int{}
	for _, id := range received {
		seen[id]++
	}
	for _, id := range ids {
		if seen[id] != 1 {
			t.Fatalf("delivery %s received %d times; all=%v", id, seen[id], received)
		}
	}
	var delivered int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM webhook_deliveries WHERE endpoint_id=$1 AND status='DELIVERED'`, endpointID).Scan(&delivered); err != nil {
		t.Fatalf("count delivered: %v", err)
	}
	if delivered != len(ids) {
		t.Fatalf("delivered rows = %d, want %d", delivered, len(ids))
	}
}

// TestIntegrationWebhookAuditResourceType guards F3: webhook lifecycle events
// must not be recorded as operator_user changes.
func TestIntegrationWebhookAuditResourceType(t *testing.T) {
	_, pool, client, app := newTenantSecurityTestServer(t)
	apiServer := httptest.NewServer(app.Handler())
	t.Cleanup(apiServer.Close)
	client.base = apiServer.URL
	ctx := context.Background()
	operatorPath := "/api/v1/cp-7f3c"

	login := client.login("admin", "admin")
	if login.MFARequired {
		t.Fatalf("bootstrap admin unexpectedly requires MFA")
	}
	token := login.AccessToken
	_, server := newDelayedWebhookReceiver(0)
	t.Cleanup(server.Close)

	created := struct {
		Webhook webhookEndpoint `json:"webhook"`
	}{}
	if status := client.requestJSON(http.MethodPost, operatorPath+"/webhooks", map[string]any{
		"name": "audit receiver", "url": server.URL, "events": []string{"refund.applied"},
	}, token, &created); status != http.StatusCreated {
		t.Fatalf("create webhook status = %d", status)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM webhook_endpoints WHERE id=$1`, created.Webhook.ID) })

	var resourceType string
	if err := pool.QueryRow(ctx, `SELECT resource_type FROM admin_events WHERE action='WEBHOOK_CREATED' AND resource_id=$1 ORDER BY created_at DESC LIMIT 1`, created.Webhook.ID).Scan(&resourceType); err != nil {
		t.Fatalf("load webhook audit event: %v", err)
	}
	if resourceType != "webhook" {
		t.Fatalf("webhook audit resource_type = %q, want webhook", resourceType)
	}
}

// TestIntegrationBackgroundJobReclaimsStaleRunning guards F2: a RUNNING row
// left by a crashed worker is reclaimed, while a fresh RUNNING row is not.
func TestIntegrationBackgroundJobReclaimsStaleRunning(t *testing.T) {
	_, pool, client, app := newTenantSecurityTestServer(t)
	apiServer := httptest.NewServer(app.Handler())
	t.Cleanup(apiServer.Close)
	client.base = apiServer.URL
	ctx := context.Background()

	login := client.login("admin", "admin")
	if login.MFARequired {
		t.Fatalf("bootstrap admin unexpectedly requires MFA")
	}
	tenantID := webhookTestTenantID(t, client, login.AccessToken)
	payload, _ := json.Marshal(auditExportJobPayload{Format: auditExportFormatCSV})

	if _, err := pool.Exec(ctx, `INSERT INTO background_jobs (id, tenant_id, kind, status, payload, attempts, max_attempts, locked_at, locked_by, run_at)
		VALUES ('reclaim-stale',$1,'AUDIT_EXPORT','RUNNING',$2::jsonb,1,3,NOW() - interval '1 hour','dead-worker',NOW() - interval '2 hours')`, tenantID, string(payload)); err != nil {
		t.Fatalf("insert stale job: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM background_jobs WHERE id='reclaim-stale'`) })
	if _, err := pool.Exec(ctx, `INSERT INTO background_jobs (id, tenant_id, kind, status, payload, attempts, max_attempts, locked_at, locked_by, run_at)
		VALUES ('reclaim-fresh',$1,'AUDIT_EXPORT','RUNNING',$2::jsonb,1,3,NOW(),'live-worker',NOW())`, tenantID, string(payload)); err != nil {
		t.Fatalf("insert fresh job: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM background_jobs WHERE id='reclaim-fresh'`) })

	processed, err := app.processNextBackgroundJob(ctx)
	if err != nil {
		t.Fatalf("process next job: %v", err)
	}
	if !processed {
		t.Fatal("stale RUNNING job was not reclaimed")
	}
	var staleStatus string
	var staleAttempts int
	if err := pool.QueryRow(ctx, `SELECT status, attempts FROM background_jobs WHERE id='reclaim-stale'`).Scan(&staleStatus, &staleAttempts); err != nil {
		t.Fatalf("reload stale job: %v", err)
	}
	if staleStatus != "DONE" || staleAttempts != 2 {
		t.Fatalf("stale job status=%s attempts=%d, want DONE/2", staleStatus, staleAttempts)
	}
	var freshOwner string
	if err := pool.QueryRow(ctx, `SELECT COALESCE(locked_by,'') FROM background_jobs WHERE id='reclaim-fresh'`).Scan(&freshOwner); err != nil {
		t.Fatalf("reload fresh job: %v", err)
	}
	if freshOwner != "live-worker" {
		t.Fatalf("fresh RUNNING job was stolen: owner=%q", freshOwner)
	}
}
