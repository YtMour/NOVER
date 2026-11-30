//go:build integration

package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// webhookReceiver is a synthetic tenant endpoint. It records what NOVER sent
// so the test can verify the signature header, and its status can be flipped
// between attempts to simulate a receiver that recovers.
type webhookReceiver struct {
	mu       sync.Mutex
	status   int
	requests []webhookReceived
}

type webhookReceived struct {
	header http.Header
	body   []byte
}

func newWebhookReceiver(status int) (*webhookReceiver, *httptest.Server) {
	receiver := &webhookReceiver{status: status}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		receiver.mu.Lock()
		receiver.requests = append(receiver.requests, webhookReceived{header: r.Header.Clone(), body: body})
		status := receiver.status
		receiver.mu.Unlock()
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	return receiver, server
}

func (r *webhookReceiver) setStatus(status int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status = status
}

func (r *webhookReceiver) last() (webhookReceived, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.requests) == 0 {
		return webhookReceived{}, false
	}
	return r.requests[len(r.requests)-1], true
}

func (r *webhookReceiver) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.requests)
}

func TestIntegrationWebhooks(t *testing.T) {
	_, pool, client, app := newTenantSecurityTestServer(t)
	apiServer := httptest.NewServer(app.Handler())
	t.Cleanup(apiServer.Close)
	client.base = apiServer.URL
	ctx := context.Background()

	login := client.login("admin", "admin")
	if login.MFARequired {
		t.Fatalf("bootstrap admin unexpectedly requires MFA")
	}
	token := login.AccessToken
	operatorPath := "/api/v1/cp-7f3c"

	okReceiver, okServer := newWebhookReceiver(http.StatusOK)
	t.Cleanup(okServer.Close)
	failReceiver, failServer := newWebhookReceiver(http.StatusInternalServerError)
	t.Cleanup(failServer.Close)

	created := struct {
		Webhook webhookEndpoint `json:"webhook"`
		Secret  string          `json:"secret"`
	}{}
	status := client.requestJSON(http.MethodPost, operatorPath+"/webhooks", map[string]any{
		"name":        "integration receiver",
		"url":         okServer.URL,
		"events":      []string{"refund.applied", "ticket.created"},
		"description": "contract test",
	}, token, &created)
	if status != http.StatusCreated {
		t.Fatalf("create webhook status = %d", status)
	}
	if created.Webhook.ID == "" || created.Webhook.URL != okServer.URL || len(created.Webhook.Events) != 2 {
		t.Fatalf("created webhook = %+v", created.Webhook)
	}
	if len(created.Secret) != 64 {
		t.Fatalf("secret length = %d, want 64 hex chars", len(created.Secret))
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM webhook_endpoints WHERE id=$1`, created.Webhook.ID) })

	// A second endpoint that fails so the retry path can be exercised.
	failing := struct {
		Webhook webhookEndpoint `json:"webhook"`
		Secret  string          `json:"secret"`
	}{}
	if status := client.requestJSON(http.MethodPost, operatorPath+"/webhooks", map[string]any{
		"name":   "failing receiver",
		"url":    failServer.URL,
		"events": []string{"refund.applied"},
	}, token, &failing); status != http.StatusCreated {
		t.Fatalf("create failing webhook status = %d", status)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM webhook_endpoints WHERE id=$1`, failing.Webhook.ID) })

	// Synchronous test delivery: signature must match the documented form.
	var testResult struct {
		OK         bool `json:"ok"`
		StatusCode int  `json:"status_code"`
	}
	if status := client.requestJSON(http.MethodPost, operatorPath+"/webhooks/"+created.Webhook.ID+"/test", nil, token, &testResult); status != http.StatusOK {
		t.Fatalf("test delivery status = %d", status)
	}
	if !testResult.OK || testResult.StatusCode != http.StatusOK {
		t.Fatalf("test delivery result = %+v", testResult)
	}
	received, ok := okReceiver.last()
	if !ok {
		t.Fatal("receiver did not record the test delivery")
	}
	timestamp := received.header.Get("X-NOVER-Timestamp")
	if timestamp == "" || received.header.Get("X-NOVER-Event") != "test" || received.header.Get("X-NOVER-Delivery") == "" {
		t.Fatalf("missing webhook headers: %v", received.header)
	}
	mac := hmac.New(sha256.New, []byte(created.Secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(received.body)
	wantSignature := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if got := received.header.Get("X-NOVER-Signature"); got != wantSignature {
		t.Fatalf("signature = %q want %q", got, wantSignature)
	}
	var envelope struct {
		ID    string `json:"id"`
		Event string `json:"event"`
		Data  struct {
			Message string `json:"message"`
		} `json:"data"`
	}
	if err := json.Unmarshal(received.body, &envelope); err != nil {
		t.Fatalf("decode webhook body: %v", err)
	}
	if envelope.ID == "" || envelope.Event != "test" || envelope.Data.Message == "" {
		t.Fatalf("envelope = %+v", envelope)
	}

	// Queue a delivery for the failing endpoint and drive the dispatcher
	// directly. First failure: PENDING with attempt 1 and a future retry.
	var tenantID string
	if err := pool.QueryRow(ctx, `SELECT tenant_id FROM webhook_endpoints WHERE id=$1`, failing.Webhook.ID).Scan(&tenantID); err != nil {
		t.Fatalf("load endpoint tenant: %v", err)
	}
	body, err := webhookPayloadBody("delivery-failing", "refund.applied", time.Now().UTC(), map[string]any{"code_id": "code-1"})
	if err != nil {
		t.Fatalf("encode delivery body: %v", err)
	}
	deliveryID := "delivery-" + t.Name()
	if _, err := pool.Exec(ctx, `INSERT INTO webhook_deliveries (id, tenant_id, endpoint_id, event, payload, status) VALUES ($1,$2,$3,'refund.applied',$4,'PENDING')`, deliveryID, tenantID, failing.Webhook.ID, body); err != nil {
		t.Fatalf("insert delivery: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM webhook_deliveries WHERE id=$1`, deliveryID) })
	if _, err := app.processWebhookBatch(ctx, 10); err != nil {
		t.Fatalf("process webhook batch: %v", err)
	}
	var status1 string
	var attempts1 int
	var nextAttempt time.Time
	if err := pool.QueryRow(ctx, `SELECT status, attempts, next_attempt_at FROM webhook_deliveries WHERE id=$1`, deliveryID).Scan(&status1, &attempts1, &nextAttempt); err != nil {
		t.Fatalf("reload delivery: %v", err)
	}
	if status1 != "PENDING" || attempts1 != 1 || !nextAttempt.After(time.Now().Add(20*time.Second)) {
		t.Fatalf("first failure status=%s attempts=%d next=%v", status1, attempts1, nextAttempt)
	}
	if failReceiver.count() != 1 {
		t.Fatalf("failing endpoint received %d requests, want 1", failReceiver.count())
	}

	// Simulate four more failed attempts: the fifth settles into DEAD.
	if _, err := pool.Exec(ctx, `UPDATE webhook_deliveries SET attempts=4, next_attempt_at=NOW() WHERE id=$1`, deliveryID); err != nil {
		t.Fatalf("prepare dead delivery: %v", err)
	}
	if _, err := app.processWebhookBatch(ctx, 10); err != nil {
		t.Fatalf("process dead delivery: %v", err)
	}
	var deadStatus string
	var deadError string
	if err := pool.QueryRow(ctx, `SELECT status, last_error FROM webhook_deliveries WHERE id=$1`, deliveryID).Scan(&deadStatus, &deadError); err != nil {
		t.Fatalf("reload dead delivery: %v", err)
	}
	if deadStatus != "DEAD" || deadError == "" {
		t.Fatalf("dead delivery status=%s error=%q", deadStatus, deadError)
	}

	// The receiver recovers; replay puts the dead row back into PENDING and the
	// next dispatcher tick delivers it.
	failReceiver.setStatus(http.StatusOK)
	if status := client.requestJSON(http.MethodPost, operatorPath+"/webhooks/deliveries/"+deliveryID+"/replay", nil, token, nil); status != http.StatusOK {
		t.Fatalf("replay status = %d", status)
	}
	if _, err := app.processWebhookBatch(ctx, 10); err != nil {
		t.Fatalf("process replayed delivery: %v", err)
	}
	var replayStatus string
	if err := pool.QueryRow(ctx, `SELECT status FROM webhook_deliveries WHERE id=$1`, deliveryID).Scan(&replayStatus); err != nil {
		t.Fatalf("reload replayed delivery: %v", err)
	}
	if replayStatus != "DELIVERED" {
		t.Fatalf("replayed delivery status = %s", replayStatus)
	}

	// Delivery log is tenant scoped and exposes the joined endpoint name.
	var deliveries struct {
		Items []webhookDelivery `json:"items"`
		Total int               `json:"total"`
	}
	if status := client.requestJSON(http.MethodGet, operatorPath+"/webhooks/deliveries?status=DELIVERED", nil, token, &deliveries); status != http.StatusOK {
		t.Fatalf("list deliveries status = %d", status)
	}
	if deliveries.Total < 1 || len(deliveries.Items) == 0 || deliveries.Items[0].EndpointName == "" {
		t.Fatalf("deliveries = %+v", deliveries)
	}

	// Cross-tenant isolation: another tenant sees none of these endpoints and
	// cannot mutate one by id.
	otherTenant := "tenant-webhook-other"
	otherUser := "user-webhook-other"
	createSecurityTenant(t, ctx, pool, otherTenant, "Webhook Other", "webhook-other", false)
	createSecurityUser(t, ctx, pool, otherTenant, otherUser, "webhook-other-owner", "OWNER", "", "owner-pass-123")
	t.Cleanup(func() { cleanupSecurityTenant(t, pool, otherTenant, otherUser) })
	otherLogin := client.login("webhook-other-owner", "owner-pass-123")
	if otherLogin.MFARequired {
		t.Fatal("unexpected MFA challenge")
	}
	var otherList struct {
		Total int `json:"total"`
	}
	if status := client.requestJSON(http.MethodGet, operatorPath+"/webhooks", nil, otherLogin.AccessToken, &otherList); status != http.StatusOK || otherList.Total != 0 {
		t.Fatalf("other tenant endpoint list status=%d total=%d", status, otherList.Total)
	}
	if status := client.requestJSON(http.MethodPut, operatorPath+"/webhooks/"+created.Webhook.ID, map[string]any{
		"name": "stolen", "url": okServer.URL, "events": []string{"refund.applied"},
	}, otherLogin.AccessToken, nil); status != http.StatusNotFound {
		t.Fatalf("cross-tenant update status = %d, want 404", status)
	}
	var otherDeliveries struct {
		Total int `json:"total"`
	}
	if status := client.requestJSON(http.MethodGet, operatorPath+"/webhooks/deliveries", nil, otherLogin.AccessToken, &otherDeliveries); status != http.StatusOK || otherDeliveries.Total != 0 {
		t.Fatalf("other tenant deliveries status=%d total=%d", status, otherDeliveries.Total)
	}
}
