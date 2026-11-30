//go:build integration

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestIntegrationWebhookRejectsPrivateTarget covers the v0.9.2 SSRF guard: a
// private destination is refused at save time, while a loopback receiver stays
// usable outside production.
func TestIntegrationWebhookRejectsPrivateTarget(t *testing.T) {
	_, pool, client, app := newTenantSecurityTestServer(t)
	apiServer := httptest.NewServer(app.Handler())
	t.Cleanup(apiServer.Close)
	client.base = apiServer.URL
	operatorPath := "/api/v1/cp-7f3c"

	login := client.login("admin", "admin")
	if login.MFARequired {
		t.Fatalf("bootstrap admin unexpectedly requires MFA")
	}
	token := login.AccessToken
	tenantID := webhookTestTenantID(t, client, token)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM webhook_endpoints WHERE tenant_id=$1`, tenantID)
	})

	status, code := client.requestError(http.MethodPost, operatorPath+"/webhooks", map[string]any{
		"name":   "private",
		"url":    "https://10.0.0.1/hook",
		"events": []string{"refund.applied"},
	}, token)
	if status != http.StatusBadRequest || code != "invalid_webhook" {
		t.Fatalf("private target status=%d code=%q want 400 invalid_webhook", status, code)
	}

	_, receiver := newDelayedWebhookReceiver(0)
	t.Cleanup(receiver.Close)
	status, code = client.requestError(http.MethodPost, operatorPath+"/webhooks", map[string]any{
		"name":   "loopback",
		"url":    receiver.URL + "/hook",
		"events": []string{"refund.applied"},
	}, token)
	if status != http.StatusCreated {
		t.Fatalf("loopback target in development status=%d code=%q want 201", status, code)
	}
}

// TestIntegrationWebhookRotateCancelsPending ensures queued deliveries do not
// get signed with a secret the receiver has not installed yet.
func TestIntegrationWebhookRotateCancelsPending(t *testing.T) {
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
	})

	created := struct {
		Webhook webhookEndpoint `json:"webhook"`
	}{}
	if status := client.requestJSON(http.MethodPost, operatorPath+"/webhooks", map[string]any{
		"name":   "rotate",
		"url":    receiver.URL + "/hook",
		"events": []string{"refund.applied"},
	}, token, &created); status != http.StatusCreated {
		t.Fatalf("create endpoint status=%d", status)
	}
	deliveryID := "rotate-test-delivery"
	if _, err := pool.Exec(ctx, `INSERT INTO webhook_deliveries (id, tenant_id, endpoint_id, event, payload, status) VALUES ($1,$2,$3,'refund.applied',$4,'PENDING')`,
		deliveryID, tenantID, created.Webhook.ID, []byte(`{"test":true}`)); err != nil {
		t.Fatalf("insert pending delivery: %v", err)
	}

	rotated := struct {
		Secret string `json:"secret"`
	}{}
	if status := client.requestJSON(http.MethodPost, operatorPath+"/webhooks/"+created.Webhook.ID+"/rotate-secret", nil, token, &rotated); status != http.StatusOK || rotated.Secret == "" {
		t.Fatalf("rotate secret status=%d secret_len=%d", status, len(rotated.Secret))
	}

	var status string
	var lastError string
	if err := pool.QueryRow(ctx, `SELECT status, COALESCE(last_error,'') FROM webhook_deliveries WHERE id=$1`, deliveryID).Scan(&status, &lastError); err != nil {
		t.Fatalf("load delivery: %v", err)
	}
	if status != "FAILED" || lastError != "secret rotated; replay after updating the receiver" {
		t.Fatalf("delivery status=%q last_error=%q", status, lastError)
	}
}

// TestIntegrationAuditExportListAndQuota covers the new history endpoint and the
// per-tenant active-job cap.
func TestIntegrationAuditExportListAndQuota(t *testing.T) {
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

	for i := 0; i < auditExportJobMaxActive; i++ {
		created := struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		}{}
		if status := client.requestJSON(http.MethodPost, operatorPath+"/audit-exports", map[string]any{"format": "csv"}, token, &created); status != http.StatusAccepted || created.ID == "" {
			t.Fatalf("create export %d status=%d id=%q", i, status, created.ID)
		}
	}

	status, code := client.requestError(http.MethodPost, operatorPath+"/audit-exports", map[string]any{"format": "csv"}, token)
	if status != http.StatusConflict || code != "export_limit_reached" {
		t.Fatalf("exceed cap status=%d code=%q want 409 export_limit_reached", status, code)
	}

	list := struct {
		Items []auditExportJobView `json:"items"`
		Limit int                  `json:"limit"`
	}{}
	if status := client.requestJSON(http.MethodGet, operatorPath+"/audit-exports?limit=10", nil, token, &list); status != http.StatusOK {
		t.Fatalf("list exports status=%d", status)
	}
	if len(list.Items) != auditExportJobMaxActive {
		t.Fatalf("list items=%d want %d", len(list.Items), auditExportJobMaxActive)
	}
	for _, item := range list.Items {
		if item.ID == "" || item.Status != backgroundJobStatusPending || item.CreatedAt.IsZero() {
			t.Fatalf("unexpected list item %+v", item)
		}
	}

	status, code = client.requestError(http.MethodGet, operatorPath+"/audit-exports?limit=0", nil, token)
	if status != http.StatusBadRequest || code != "invalid_pagination" {
		t.Fatalf("bad limit status=%d code=%q want 400 invalid_pagination", status, code)
	}
}
