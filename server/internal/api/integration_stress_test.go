//go:build integration && stress

package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// Stress coverage for the v0.9.1 concurrency fixes:
//   - many due webhook deliveries claimed by several dispatchers at once must
//     be delivered exactly once (no duplicate, no loss);
//   - many background jobs claimed by several workers at once must run once.
//
// Run with: TEST_DATABASE_URL=... TEST_STORAGE_DIR=... go test -tags=integration,stress -run TestStress ./internal/api -v

func TestStressWebhookDispatchThroughput(t *testing.T) {
	if testing.Short() {
		t.Skip("stress test skipped in -short mode")
	}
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
	receiver, server := newDelayedWebhookReceiver(3 * time.Millisecond)
	t.Cleanup(server.Close)

	created := struct {
		Webhook webhookEndpoint `json:"webhook"`
	}{}
	if status := client.requestJSON(http.MethodPost, operatorPath+"/webhooks", map[string]any{
		"name": "stress receiver", "url": server.URL, "events": []string{"refund.applied"},
	}, token, &created); status != http.StatusCreated {
		t.Fatalf("create webhook status = %d", status)
	}
	endpointID := created.Webhook.ID
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM webhook_endpoints WHERE id=$1`, endpointID) })

	const deliveries = 300
	const dispatchers = 4
	if _, err := pool.Exec(ctx, `
		INSERT INTO webhook_deliveries (id, tenant_id, endpoint_id, event, payload, status)
		SELECT 'stress-' || g, $1, $2, 'refund.applied',
		       jsonb_build_object('id','stress-' || g, 'event','refund.applied','created_at', NOW()), 'PENDING'
		FROM generate_series(1, $3) AS g`, tenantID, endpointID, deliveries); err != nil {
		t.Fatalf("seed deliveries: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM webhook_deliveries WHERE endpoint_id=$1`, endpointID) })

	started := time.Now()
	var wg sync.WaitGroup
	errs := make([]error, dispatchers)
	for i := 0; i < dispatchers; i++ {
		wg.Add(1)
		go func(slot int) {
			defer wg.Done()
			for {
				n, err := app.processWebhookBatch(ctx, 100)
				if err != nil {
					errs[slot] = err
					return
				}
				if n == 0 {
					return
				}
			}
		}(i)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatalf("dispatcher error: %v", err)
		}
	}
	elapsed := time.Since(started)

	received := receiver.snapshot()
	if len(received) != deliveries {
		t.Fatalf("received %d deliveries, want %d", len(received), deliveries)
	}
	seen := make(map[string]int, deliveries)
	for _, id := range received {
		seen[id]++
	}
	for i := 1; i <= deliveries; i++ {
		id := fmt.Sprintf("stress-%d", i)
		if seen[id] != 1 {
			t.Fatalf("delivery %s received %d times", id, seen[id])
		}
	}
	var delivered int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM webhook_deliveries WHERE endpoint_id=$1 AND status='DELIVERED'`, endpointID).Scan(&delivered); err != nil {
		t.Fatalf("count delivered: %v", err)
	}
	if delivered != deliveries {
		t.Fatalf("delivered rows = %d, want %d", delivered, deliveries)
	}
	t.Logf("webhook stress: %d deliveries via %d dispatchers in %s (%.0f/s)", deliveries, dispatchers, elapsed, float64(deliveries)/elapsed.Seconds())
}

func TestStressBackgroundJobWorkers(t *testing.T) {
	if testing.Short() {
		t.Skip("stress test skipped in -short mode")
	}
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

	const jobs = 40
	const workers = 4
	if _, err := pool.Exec(ctx, `
		INSERT INTO background_jobs (id, tenant_id, kind, status, payload, max_attempts)
		SELECT 'stress-job-' || g, $1, 'AUDIT_EXPORT', 'PENDING', '{"format":"csv"}'::jsonb, 3
		FROM generate_series(1, $2) AS g`, tenantID, jobs); err != nil {
		t.Fatalf("seed jobs: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM background_jobs WHERE id LIKE 'stress-job-%'`) })

	started := time.Now()
	var wg sync.WaitGroup
	claimed := make([]int, workers)
	errs := make([]error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(slot int) {
			defer wg.Done()
			for {
				ok, err := app.processNextBackgroundJob(ctx)
				if err != nil {
					errs[slot] = err
					return
				}
				if !ok {
					return
				}
				claimed[slot]++
			}
		}(i)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatalf("worker error: %v", err)
		}
	}
	total := 0
	for _, n := range claimed {
		total += n
	}
	if total != jobs {
		t.Fatalf("workers processed %d jobs, want %d (duplicate claim or loss)", total, jobs)
	}
	var done int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM background_jobs WHERE id LIKE 'stress-job-%' AND status='DONE'`).Scan(&done); err != nil {
		t.Fatalf("count done jobs: %v", err)
	}
	if done != jobs {
		t.Fatalf("DONE jobs = %d, want %d", done, jobs)
	}
	t.Logf("job stress: %d exports via %d workers in %s", jobs, workers, time.Since(started))
}
