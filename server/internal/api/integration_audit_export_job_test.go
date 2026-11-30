//go:build integration

package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/YtMour/NOVER/server/internal/config"
	"github.com/YtMour/NOVER/server/internal/db"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

// TestIntegrationAuditExportJob is the v0.9.0 B-line closure for asynchronous
// audit exports.
//
// Two synthetic tenants each own audit probes. Tenant A creates a CSV job over
// the real routes; the test then drains the queue through
// processNextBackgroundJob (no goroutine, no ticker) and asserts:
//   - the job reaches DONE with one attempt and a 24h expiry,
//   - the downloaded CSV has the same header and rows as the synchronous
//     /audit-events/export response for the same tenant,
//   - a JSON job echoes the normalized RFC3339 bound,
//   - tenant B and unknown ids get 404 export_not_found,
//   - an expired result keeps DONE metadata but loses download_url and 404s,
//   - a role without audit.read gets 403 operator_permission_required.
func TestIntegrationAuditExportJob(t *testing.T) {
	_, pool, client, app := newBackgroundJobIntegrationServer(t)
	ctx := context.Background()
	suffix := time.Now().UnixNano()

	const (
		operatorPath   = "/api/v1/cp-7f3c"
		tenantPassword = "integration-audit-job-password"
	)
	tenantA := fmt.Sprintf("int-job-a-%d", suffix)
	tenantB := fmt.Sprintf("int-job-b-%d", suffix)
	usernameA := fmt.Sprintf("intjoba%d", suffix)
	usernameB := fmt.Sprintf("intjobb%d", suffix)
	usernameAnalyst := fmt.Sprintf("intjobanalyst%d", suffix)

	userA, _ := createIsolationTenant(t, ctx, pool, tenantA, "Audit Job Space A", usernameA, tenantPassword)
	userB, _ := createIsolationTenant(t, ctx, pool, tenantB, "Audit Job Space B", usernameB, tenantPassword)

	// Cleanups are LIFO: users, then jobs, then tenants (background_jobs has a
	// tenant foreign key, so it must be deleted before the tenant row).
	t.Cleanup(func() { cleanupIsolationTenant(ctx, t, pool, tenantA) })
	t.Cleanup(func() { cleanupIsolationTenant(ctx, t, pool, tenantB) })
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, `DELETE FROM background_jobs WHERE tenant_id IN ($1, $2)`, tenantA, tenantB); err != nil {
			t.Logf("cleanup background jobs failed: %v", err)
		}
	})
	t.Cleanup(func() { cleanupIntegrationUser(ctx, t, pool, userA, usernameA) })
	t.Cleanup(func() { cleanupIntegrationUser(ctx, t, pool, userB, usernameB) })

	loginA := client.login(usernameA, tenantPassword)
	tokenA := loginA.AccessToken
	if loginA.Session.TenantID != tenantA {
		t.Fatalf("tenant A session tenant_id = %q, want %q", loginA.Session.TenantID, tenantA)
	}
	tokenB := client.login(usernameB, tenantPassword).AccessToken

	// Three probes for tenant A, one for tenant B. Probe rows are inserted
	// directly so the assertions can identify exactly the exported rows.
	insertProbe := func(tenantID, probeID string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO admin_events (id, tenant_id, actor, action, resource_type, resource_id, metadata_json) VALUES ($1,$2,'integration-audit-job','AUDIT_JOB_PROBE','audit_job_probe',$3,jsonb_build_object('probe',$3::text))`, "evt-"+probeID, tenantID, probeID); err != nil {
			t.Fatalf("insert audit probe %q: %v", probeID, err)
		}
	}
	probesA := []string{
		fmt.Sprintf("int-job-probe-a1-%d", suffix),
		fmt.Sprintf("int-job-probe-a2-%d", suffix),
		fmt.Sprintf("int-job-probe-a3-%d", suffix),
	}
	for _, probe := range probesA {
		insertProbe(tenantA, probe)
	}
	probeB := fmt.Sprintf("int-job-probe-b-%d", suffix)
	insertProbe(tenantB, probeB)

	// --- CSV job: create -> 202 -> worker -> DONE -> download ---------------
	var created struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if status := client.requestJSON(http.MethodPost, operatorPath+"/audit-exports", map[string]any{"format": "csv"}, tokenA, &created); status != http.StatusAccepted {
		t.Fatalf("create CSV job status = %d", status)
	}
	if created.ID == "" || created.Status != backgroundJobStatusPending {
		t.Fatalf("create CSV job body = %#v", created)
	}

	var storedKind, storedStatus, storedCreator, storedPayload string
	if err := pool.QueryRow(ctx, `SELECT kind, status, created_by, payload::text FROM background_jobs WHERE id=$1 AND tenant_id=$2`, created.ID, tenantA).Scan(&storedKind, &storedStatus, &storedCreator, &storedPayload); err != nil {
		t.Fatalf("load enqueued job: %v", err)
	}
	if storedKind != backgroundJobKindAuditExport || storedStatus != backgroundJobStatusPending {
		t.Fatalf("stored job kind=%q status=%q", storedKind, storedStatus)
	}
	if storedCreator != usernameA {
		t.Fatalf("stored job created_by = %q, want %q", storedCreator, usernameA)
	}
	var storedFilter auditExportJobPayload
	if err := json.Unmarshal([]byte(storedPayload), &storedFilter); err != nil {
		t.Fatalf("decode stored payload %q: %v", storedPayload, err)
	}
	if storedFilter.Format != auditExportFormatCSV || storedFilter.From != nil || storedFilter.To != nil {
		t.Fatalf("stored payload = %#v", storedFilter)
	}

	drainBackgroundJobs(t, ctx, app, created.ID)

	firstJob := loadAuditExportJobHTTP(t, client, tokenA, created.ID)
	if firstJob.Status != backgroundJobStatusDone || firstJob.Attempts != 1 {
		t.Fatalf("CSV job status=%q attempts=%d, want DONE/1", firstJob.Status, firstJob.Attempts)
	}
	if firstJob.Result == nil {
		t.Fatal("CSV job DONE without result")
	}
	if firstJob.Result.Rows != len(probesA) {
		t.Fatalf("CSV job rows = %d, want %d", firstJob.Result.Rows, len(probesA))
	}
	if firstJob.Result.Format != auditExportFormatCSV || firstJob.Result.SizeBytes <= 0 {
		t.Fatalf("CSV job result = %#v", firstJob.Result)
	}
	if want := fmt.Sprintf("/api/v1/cp-7f3c/audit-exports/%s/download", created.ID); firstJob.Result.DownloadURL != want {
		t.Fatalf("download_url = %q, want %q", firstJob.Result.DownloadURL, want)
	}
	assertExpiryNear(t, firstJob.Result.ExpiresAt, time.Now().Add(auditExportJobTTL))

	status, headers, body := rawBackgroundJobRequest(t, client, http.MethodGet, firstJob.Result.DownloadURL, tokenA)
	if status != http.StatusOK {
		t.Fatalf("download CSV job status = %d; body = %s", status, body)
	}
	if contentType := headers.Get("Content-Type"); contentType != "text/csv; charset=utf-8" {
		t.Fatalf("CSV download content type = %q", contentType)
	}
	wantDisposition := `attachment; filename="audit-events-` + time.Now().UTC().Format("20060102") + `.csv"`
	if disposition := headers.Get("Content-Disposition"); disposition != wantDisposition {
		t.Fatalf("CSV download disposition = %q, want %q", disposition, wantDisposition)
	}
	jobRecords := readCSVRecords(t, body, "job CSV")

	// The synchronous export must still be byte-for-byte the same document for
	// the same tenant; share the comparison so a divergence names the row.
	status, _, syncBody := rawBackgroundJobRequest(t, client, http.MethodGet, operatorPath+"/audit-events/export?format=csv&limit=5000", tokenA)
	if status != http.StatusOK {
		t.Fatalf("synchronous export status = %d; body = %s", status, syncBody)
	}
	syncRecords := readCSVRecords(t, syncBody, "sync CSV")
	if len(jobRecords) != len(probesA)+1 {
		t.Fatalf("job CSV row count = %d, want header + %d", len(jobRecords), len(probesA))
	}
	if len(jobRecords) != len(syncRecords) {
		t.Fatalf("job CSV rows = %d, sync CSV rows = %d", len(jobRecords), len(syncRecords))
	}
	for index := range syncRecords {
		if !reflect.DeepEqual(jobRecords[index], syncRecords[index]) {
			t.Fatalf("CSV row %d differs: job=%#v sync=%#v", index, jobRecords[index], syncRecords[index])
		}
	}
	if got := jobRecords[0]; !reflect.DeepEqual(got, auditExportCSVHeader) {
		t.Fatalf("job CSV header = %#v", got)
	}
	exported := make(map[string]bool, len(jobRecords)-1)
	for _, record := range jobRecords[1:] {
		exported[record[4]] = true
	}
	for _, probe := range probesA {
		if !exported[probe] {
			t.Fatalf("job CSV is missing probe %q", probe)
		}
	}
	if exported[probeB] {
		t.Fatalf("job CSV leaked tenant B probe %q", probeB)
	}

	// --- JSON job with a bound ----------------------------------------------
	from := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	var createdJSON struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if status := client.requestJSON(http.MethodPost, operatorPath+"/audit-exports", map[string]any{"format": "json", "from": from.Format(time.RFC3339)}, tokenA, &createdJSON); status != http.StatusAccepted {
		t.Fatalf("create JSON job status = %d", status)
	}
	drainBackgroundJobs(t, ctx, app, createdJSON.ID)
	jsonJob := loadAuditExportJobHTTP(t, client, tokenA, createdJSON.ID)
	if jsonJob.Status != backgroundJobStatusDone || jsonJob.Result == nil || jsonJob.Result.Format != auditExportFormatJSON {
		t.Fatalf("JSON job = %#v", jsonJob)
	}
	status, headers, body = rawBackgroundJobRequest(t, client, http.MethodGet, jsonJob.Result.DownloadURL, tokenA)
	if status != http.StatusOK {
		t.Fatalf("download JSON job status = %d; body = %s", status, body)
	}
	if contentType := headers.Get("Content-Type"); contentType != "application/json; charset=utf-8" {
		t.Fatalf("JSON download content type = %q", contentType)
	}
	var envelope struct {
		Items []auditExportItem `json:"items"`
		Total int               `json:"total"`
		From  *string           `json:"from"`
		To    *string           `json:"to"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("decode JSON export file: %v (%s)", err, body)
	}
	if envelope.Total != len(probesA) || len(envelope.Items) != len(probesA) {
		t.Fatalf("JSON export total=%d items=%d, want %d", envelope.Total, len(envelope.Items), len(probesA))
	}
	if envelope.From == nil || *envelope.From != from.Format(time.RFC3339) {
		t.Fatalf("JSON export from = %v, want %q", envelope.From, from.Format(time.RFC3339))
	}
	if envelope.To != nil {
		t.Fatalf("JSON export to = %v, want null", envelope.To)
	}

	// --- validation and tenant isolation ------------------------------------
	for _, test := range []struct {
		name string
		body map[string]any
	}{
		{name: "unknown format", body: map[string]any{"format": "xml"}},
		{name: "bad from", body: map[string]any{"format": "csv", "from": "2026-11-01"}},
		{name: "reversed bounds", body: map[string]any{"format": "csv", "from": "2026-11-30T00:00:00Z", "to": "2026-11-01T00:00:00Z"}},
	} {
		status, body := client.request(http.MethodPost, operatorPath+"/audit-exports", test.body, tokenA)
		expectAPICode(t, "rejected "+test.name, status, body, http.StatusBadRequest, "invalid_audit_export")
	}

	status, body = client.request(http.MethodPost, operatorPath+"/audit-exports", "not-an-object", tokenA)
	expectAPICode(t, "malformed JSON body", status, body, http.StatusBadRequest, "invalid_json")

	status, body = client.request(http.MethodGet, operatorPath+"/audit-exports/"+created.ID, nil, tokenB)
	expectAPICode(t, "tenant B reads tenant A job", status, body, http.StatusNotFound, "export_not_found")
	status, _, body = rawBackgroundJobRequest(t, client, http.MethodGet, firstJob.Result.DownloadURL, tokenB)
	expectAPICode(t, "tenant B downloads tenant A job", status, body, http.StatusNotFound, "export_not_found")
	status, body = client.request(http.MethodGet, operatorPath+"/audit-exports/job-does-not-exist", nil, tokenA)
	expectAPICode(t, "unknown job id", status, body, http.StatusNotFound, "export_not_found")

	// --- failure path: one retry, then FAILED -------------------------------
	// An unsupported kind proves the generic retry/FAILED bookkeeping without a
	// second export fixture: attempt 1 schedules a retry, attempt 2 hits
	// max_attempts and parks the row.
	brokenJobID := fmt.Sprintf("job-broken-%d", suffix)
	if _, err := pool.Exec(ctx, `INSERT INTO background_jobs (id, tenant_id, kind, status, payload, max_attempts) VALUES ($1,$2,'UNSUPPORTED','PENDING','{}'::jsonb,2)`, brokenJobID, tenantA); err != nil {
		t.Fatalf("insert unsupported job: %v", err)
	}
	if processed, err := app.processNextBackgroundJob(ctx); err != nil || !processed {
		t.Fatalf("process unsupported job: processed=%v err=%v", processed, err)
	}
	var brokenStatus, brokenError string
	var brokenAttempts int
	if err := pool.QueryRow(ctx, `SELECT status, attempts, COALESCE(last_error, '') FROM background_jobs WHERE id=$1`, brokenJobID).Scan(&brokenStatus, &brokenAttempts, &brokenError); err != nil {
		t.Fatalf("reload unsupported job after first attempt: %v", err)
	}
	if brokenStatus != backgroundJobStatusPending || brokenAttempts != 1 {
		t.Fatalf("unsupported job after first attempt status=%q attempts=%d, want PENDING/1", brokenStatus, brokenAttempts)
	}
	if !strings.Contains(brokenError, "unsupported background job kind") {
		t.Fatalf("unsupported job last_error = %q", brokenError)
	}
	if _, err := pool.Exec(ctx, `UPDATE background_jobs SET run_at=NOW() WHERE id=$1`, brokenJobID); err != nil {
		t.Fatalf("make retry due: %v", err)
	}
	if processed, err := app.processNextBackgroundJob(ctx); err != nil || !processed {
		t.Fatalf("process unsupported job retry: processed=%v err=%v", processed, err)
	}
	if err := pool.QueryRow(ctx, `SELECT status, attempts FROM background_jobs WHERE id=$1`, brokenJobID).Scan(&brokenStatus, &brokenAttempts); err != nil {
		t.Fatalf("reload unsupported job after retry: %v", err)
	}
	if brokenStatus != backgroundJobStatusFailed || brokenAttempts != 2 {
		t.Fatalf("unsupported job after retry status=%q attempts=%d, want FAILED/2", brokenStatus, brokenAttempts)
	}

	// --- expiry: DONE metadata stays, download disappears -------------------
	expiredAt := time.Now().Add(-time.Minute).UTC()
	if _, err := pool.Exec(ctx, `UPDATE background_jobs SET result = jsonb_set(result, '{expires_at}', to_jsonb($2::text)) WHERE id=$1`, created.ID, expiredAt.Format(time.RFC3339Nano)); err != nil {
		t.Fatalf("expire job result: %v", err)
	}
	expiredJob := loadAuditExportJobHTTP(t, client, tokenA, created.ID)
	if expiredJob.Status != backgroundJobStatusDone || expiredJob.Result == nil {
		t.Fatalf("expired job = %#v", expiredJob)
	}
	if expiredJob.Result.DownloadURL != "" {
		t.Fatalf("expired job download_url = %q, want empty", expiredJob.Result.DownloadURL)
	}
	status, body = client.request(http.MethodGet, operatorPath+"/audit-exports/"+created.ID+"/download", nil, tokenA)
	expectAPICode(t, "expired job download", status, body, http.StatusNotFound, "export_not_found")

	// --- audit.read is required ---------------------------------------------
	analystID, analystMembershipID := createAnalystOperator(t, ctx, pool, tenantA, usernameAnalyst, tenantPassword)
	t.Cleanup(func() { cleanupIntegrationUser(ctx, t, pool, analystID, usernameAnalyst) })
	analystToken := client.login(usernameAnalyst, tenantPassword).AccessToken
	if analystMembershipID == "" {
		t.Fatal("analyst membership was not created")
	}
	status, body = client.request(http.MethodPost, operatorPath+"/audit-exports", map[string]any{"format": "csv"}, analystToken)
	expectAPICode(t, "analyst creates export job", status, body, http.StatusForbidden, "operator_permission_required")
	status, body = client.request(http.MethodGet, operatorPath+"/audit-exports/"+createdJSON.ID, nil, analystToken)
	expectAPICode(t, "analyst reads export job", status, body, http.StatusForbidden, "operator_permission_required")
}

// backgroundJobStatusView mirrors the GET /audit-exports/{id} body.
type backgroundJobStatusView struct {
	ID        string  `json:"id"`
	Status    string  `json:"status"`
	Attempts  int     `json:"attempts"`
	LastError *string `json:"last_error"`
	Result    *struct {
		Rows        int       `json:"rows"`
		SizeBytes   int64     `json:"size_bytes"`
		Format      string    `json:"format"`
		ExpiresAt   time.Time `json:"expires_at"`
		DownloadURL string    `json:"download_url"`
	} `json:"result"`
}

// newBackgroundJobIntegrationServer mounts only the routes this contract owns
// plus operator login, so the test exercises the real middleware chain without
// requiring app.go to be edited by this line.
func newBackgroundJobIntegrationServer(t *testing.T) (*httptest.Server, *pgxpool.Pool, *testClient, *App) {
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
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	app := New(pool, cfg, logger)

	mux := chi.NewRouter()
	mux.Route("/api/v1/cp-7f3c", func(r chi.Router) {
		r.Post("/login", app.operatorLogin)
		r.Group(func(r chi.Router) {
			r.Use(app.requireOperator)
			app.mountOperatorAuditJobRoutes(r)
			app.mountOperatorAuditExportRoutes(r)
		})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server, pool, &testClient{t: t, base: server.URL}, app
}

// drainBackgroundJobs processes every due job until the queue is empty, so the
// test never depends on which row the worker happens to claim first.
func drainBackgroundJobs(t *testing.T, ctx context.Context, app *App, jobID string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		processed, err := app.processNextBackgroundJob(ctx)
		if err != nil {
			t.Fatalf("process background job: %v", err)
		}
		if !processed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("background queue did not drain")
		}
	}
	var status string
	if err := app.db.QueryRow(ctx, `SELECT status FROM background_jobs WHERE id=$1`, jobID).Scan(&status); err != nil {
		t.Fatalf("reload job %s after drain: %v", jobID, err)
	}
	if status == backgroundJobStatusPending || status == backgroundJobStatusRunning {
		t.Fatalf("job %s still %s after drain", jobID, status)
	}
}

// loadAuditExportJobHTTP reads the status endpoint and fails on anything but 200.
func loadAuditExportJobHTTP(t *testing.T, client *testClient, token, jobID string) backgroundJobStatusView {
	t.Helper()
	var job backgroundJobStatusView
	status := client.requestJSON(http.MethodGet, "/api/v1/cp-7f3c/audit-exports/"+jobID, nil, token, &job)
	if status != http.StatusOK {
		t.Fatalf("GET audit export job %s status = %d", jobID, status)
	}
	return job
}

// rawBackgroundJobRequest performs one raw request so headers and file bytes can
// be inspected.
func rawBackgroundJobRequest(t *testing.T, client *testClient, method, path, token string) (int, http.Header, []byte) {
	t.Helper()
	request, err := http.NewRequest(method, client.base+path, nil)
	if err != nil {
		t.Fatalf("build request %s %s: %v", method, path, err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s failed: %v", method, path, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read response %s %s: %v", method, path, err)
	}
	return response.StatusCode, response.Header.Clone(), body
}

// readCSVRecords parses one export body with the documented header rules.
func readCSVRecords(t *testing.T, body []byte, label string) [][]string {
	t.Helper()
	records, err := csv.NewReader(strings.NewReader(string(body))).ReadAll()
	if err != nil {
		t.Fatalf("parse %s: %v (%s)", label, err, body)
	}
	if len(records) == 0 {
		t.Fatalf("%s is empty", label)
	}
	if !reflect.DeepEqual(records[0], auditExportCSVHeader) {
		t.Fatalf("%s header = %#v", label, records[0])
	}
	return records
}

// assertExpiryNear allows generous clock slack for job execution.
func assertExpiryNear(t *testing.T, expiresAt, want time.Time) {
	t.Helper()
	if delta := expiresAt.Sub(want); delta < -2*time.Minute || delta > 2*time.Minute {
		t.Fatalf("expiry = %s, want about %s (delta %s)", expiresAt, want, delta)
	}
}

// createAnalystOperator inserts an ANALYST membership in an existing tenant; that
// role intentionally lacks audit.read, so the API must answer 403.
func createAnalystOperator(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tenantID, username, password string) (userID, membershipID string) {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash analyst password: %v", err)
	}
	userID = tenantID + "-analyst"
	membershipID = tenantID + "-analyst-membership"
	if _, err := pool.Exec(ctx, `INSERT INTO operator_users (id, username, display_name, password_hash) VALUES ($1,$2,$3,$4)`, userID, username, "Audit Job Analyst", string(hash)); err != nil {
		t.Fatalf("insert analyst user: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO tenant_memberships (id, tenant_id, user_id, role, status) VALUES ($1,$2,$3,'ANALYST','ACTIVE')`, membershipID, tenantID, userID); err != nil {
		t.Fatalf("insert analyst membership: %v", err)
	}
	return userID, membershipID
}
