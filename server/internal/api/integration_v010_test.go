//go:build integration

package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestIntegrationOpsHealth covers GET /ops/health: one tenant-scoped aggregate
// for the console health strip.
func TestIntegrationOpsHealth(t *testing.T) {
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
	_, receiver := newDelayedWebhookReceiver(0)
	t.Cleanup(receiver.Close)
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM webhook_endpoints WHERE tenant_id=$1`, tenantID)
		_, _ = pool.Exec(ctx, `DELETE FROM background_jobs WHERE tenant_id=$1`, tenantID)
	})

	created := struct {
		Webhook webhookEndpoint `json:"webhook"`
	}{}
	if status := client.requestJSON(http.MethodPost, operatorPath+"/webhooks", map[string]any{
		"name": "health", "url": receiver.URL + "/hook", "events": []string{"refund.applied"},
	}, token, &created); status != http.StatusCreated {
		t.Fatalf("create endpoint status=%d", status)
	}
	for _, row := range []struct{ id, status string }{{"health-failed", "FAILED"}, {"health-dead", "DEAD"}} {
		if _, err := pool.Exec(ctx, `INSERT INTO webhook_deliveries (id, tenant_id, endpoint_id, event, payload, status) VALUES ($1,$2,$3,'refund.applied','{}'::jsonb,$4)`, row.id, tenantID, created.Webhook.ID, row.status); err != nil {
			t.Fatalf("insert %s delivery: %v", row.status, err)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO background_jobs (id, tenant_id, kind, status, payload, last_error) VALUES ('health-export-failed',$1,'AUDIT_EXPORT','FAILED','{}'::jsonb,'boom'), ('health-export-pending',$1,'AUDIT_EXPORT','PENDING','{}'::jsonb,'')`, tenantID); err != nil {
		t.Fatalf("insert export jobs: %v", err)
	}

	var health opsHealthView
	if status := client.requestJSON(http.MethodGet, operatorPath+"/ops/health", nil, token, &health); status != http.StatusOK {
		t.Fatalf("health status=%d", status)
	}
	if health.FailedWebhooks != 1 || health.DeadWebhooks != 1 || health.FailedExports != 1 || health.ActiveExports != 1 {
		t.Fatalf("unexpected health counts %+v", health)
	}
	if health.GeneratedAt.IsZero() {
		t.Fatalf("health generated_at is zero")
	}
}

// TestIntegrationAuditExportCancel covers DELETE /audit-exports/{id}.
func TestIntegrationAuditExportCancel(t *testing.T) {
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
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM background_jobs WHERE tenant_id=$1`, tenantID)
	})

	created := struct {
		ID string `json:"id"`
	}{}
	if status := client.requestJSON(http.MethodPost, operatorPath+"/audit-exports", map[string]any{"format": "csv"}, token, &created); status != http.StatusAccepted {
		t.Fatalf("create export status=%d", status)
	}
	cancelled := struct {
		Status    string `json:"status"`
		Cancelled bool   `json:"cancelled"`
	}{}
	if status := client.requestJSON(http.MethodDelete, operatorPath+"/audit-exports/"+created.ID, nil, token, &cancelled); status != http.StatusOK || !cancelled.Cancelled {
		t.Fatalf("cancel status=%d payload=%+v", status, cancelled)
	}
	var status string
	var lastError string
	if err := pool.QueryRow(ctx, `SELECT status, COALESCE(last_error,'') FROM background_jobs WHERE id=$1`, created.ID).Scan(&status, &lastError); err != nil {
		t.Fatalf("load cancelled job: %v", err)
	}
	if status != backgroundJobStatusFailed || lastError != "cancelled by operator" {
		t.Fatalf("cancelled job status=%q error=%q", status, lastError)
	}
	if code := requestCode(t, client, http.MethodDelete, operatorPath+"/audit-exports/"+created.ID, nil, token, http.StatusConflict); code != "export_not_cancellable" {
		t.Fatalf("second cancel code=%q", code)
	}
	if code := requestCode(t, client, http.MethodDelete, operatorPath+"/audit-exports/does-not-exist", nil, token, http.StatusNotFound); code != "export_not_found" {
		t.Fatalf("unknown cancel code=%q", code)
	}
}

// TestIntegrationWebhookSoftDelete keeps delivery history after endpoint removal
// and refuses replays through a deleted endpoint.
func TestIntegrationWebhookSoftDelete(t *testing.T) {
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
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM webhook_endpoints WHERE tenant_id=$1`, tenantID)
	})

	created := struct {
		Webhook webhookEndpoint `json:"webhook"`
	}{}
	if status := client.requestJSON(http.MethodPost, operatorPath+"/webhooks", map[string]any{
		"name": "soft-delete", "url": "https://example.com/hook", "events": []string{"refund.applied"},
	}, token, &created); status != http.StatusCreated {
		t.Fatalf("create endpoint status=%d", status)
	}
	deliveryID := "soft-delete-delivery"
	if _, err := pool.Exec(ctx, `INSERT INTO webhook_deliveries (id, tenant_id, endpoint_id, event, payload, status) VALUES ($1,$2,$3,'refund.applied','{}'::jsonb,'FAILED')`, deliveryID, tenantID, created.Webhook.ID); err != nil {
		t.Fatalf("insert delivery: %v", err)
	}

	if status := client.requestJSON(http.MethodDelete, operatorPath+"/webhooks/"+created.Webhook.ID, nil, token, nil); status != http.StatusOK {
		t.Fatalf("soft delete status=%d", status)
	}
	list := struct {
		Items []webhookEndpoint `json:"items"`
	}{}
	if status := client.requestJSON(http.MethodGet, operatorPath+"/webhooks", nil, token, &list); status != http.StatusOK {
		t.Fatalf("list endpoints status=%d", status)
	}
	if len(list.Items) != 0 {
		t.Fatalf("deleted endpoint still listed: %+v", list.Items)
	}

	deliveries := struct {
		Items []struct {
			ID           string `json:"id"`
			EndpointName string `json:"endpoint_name"`
		} `json:"items"`
	}{}
	if status := client.requestJSON(http.MethodGet, operatorPath+"/webhooks/deliveries", nil, token, &deliveries); status != http.StatusOK {
		t.Fatalf("list deliveries status=%d", status)
	}
	found := false
	for _, item := range deliveries.Items {
		if item.ID == deliveryID && item.EndpointName == "soft-delete" {
			found = true
		}
	}
	if !found {
		t.Fatalf("delivery history lost after soft delete: %+v", deliveries.Items)
	}
	if code := requestCode(t, client, http.MethodPost, operatorPath+"/webhooks/deliveries/"+deliveryID+"/replay", nil, token, http.StatusConflict); code != "webhook_disabled" {
		t.Fatalf("replay deleted endpoint code=%q", code)
	}
	if code := requestCode(t, client, http.MethodDelete, operatorPath+"/webhooks/"+created.Webhook.ID, nil, token, http.StatusNotFound); code != "webhook_not_found" {
		t.Fatalf("second delete code=%q", code)
	}
}

// TestIntegrationAuditResourceIDFilter powers cross-module deep links.
func TestIntegrationAuditResourceIDFilter(t *testing.T) {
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
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM webhook_endpoints WHERE tenant_id=$1`, tenantID)
	})

	created := struct {
		Webhook webhookEndpoint `json:"webhook"`
	}{}
	if status := client.requestJSON(http.MethodPost, operatorPath+"/webhooks", map[string]any{
		"name": "audit-filter", "url": "https://example.com/hook", "events": []string{"refund.applied"},
	}, token, &created); status != http.StatusCreated {
		t.Fatalf("create endpoint status=%d", status)
	}

	events := struct {
		Items []struct {
			ResourceID   string `json:"resource_id"`
			ResourceType string `json:"resource_type"`
		} `json:"items"`
		Total int `json:"total"`
	}{}
	path := fmt.Sprintf("%s/audit-events?resource_type=webhook&resource_id=%s", operatorPath, created.Webhook.ID)
	if status := client.requestJSON(http.MethodGet, path, nil, token, &events); status != http.StatusOK {
		t.Fatalf("filtered audit status=%d", status)
	}
	if events.Total == 0 || len(events.Items) == 0 {
		t.Fatalf("resource_id filter returned no events")
	}
	for _, item := range events.Items {
		if item.ResourceID != created.Webhook.ID || item.ResourceType != "webhook" {
			t.Fatalf("filter leaked unrelated event: %+v", item)
		}
	}
	if code := requestCode(t, client, http.MethodGet, operatorPath+"/audit-events?resource_id="+strings.Repeat("a", 129), nil, token, http.StatusBadRequest); code != "invalid_audit_filter" {
		t.Fatalf("oversized resource_id code=%q", code)
	}
}

// requestCode issues a request and returns the API error code, failing the test
// when the status does not match.
func requestCode(t *testing.T, client *testClient, method, path string, body any, token string, wantStatus int) string {
	t.Helper()
	status, code := client.requestError(method, path, body, token)
	if status != wantStatus {
		t.Fatalf("%s %s status=%d code=%q want %d", method, path, status, code, wantStatus)
	}
	return code
}
