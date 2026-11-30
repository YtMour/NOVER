package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
)

// Asynchronous audit export (v0.9.0, B line).
//
// The synchronous GET /audit-events/export stays capped at 5000 rows. Larger
// windows go through POST /audit-exports: the handler writes one
// background_jobs row and answers 202, the worker renders the same CSV/JSON
// bytes to STORAGE_DIR/tenants/{tenant}/exports/{job}.{ext}, and the job can be
// downloaded for 24 hours. Every read pins tenant_id to the operator session, so
// guessing another tenant's job id yields 404 export_not_found.

const (
	// auditExportJobTTL is how long a finished file stays downloadable.
	auditExportJobTTL = 24 * time.Hour

	// auditExportJobMaxRows bounds one asynchronous export so a huge tenant
	// cannot exhaust worker memory or disk in a single job.
	auditExportJobMaxRows = 200000

	// auditExportJobMaxActive bounds concurrent PENDING/RUNNING jobs per tenant.
	auditExportJobMaxActive = 3

	// auditExportJobMaxAttempts is the row default, restated here so the insert
	// does not depend on the column default.
	auditExportJobMaxAttempts = 3

	// auditExportJobDownloadableStatus is the only status that serves a file.
	auditExportJobDownloadableStatus = "DONE"
)

// auditExportJobPayload is the stored request shape. from/to are nullable
// RFC3339 strings so the payload round-trips through the same validator as the
// synchronous query string.
type auditExportJobPayload struct {
	Format string  `json:"format"`
	From   *string `json:"from,omitempty"`
	To     *string `json:"to,omitempty"`
}

// auditExportJobRequest is the accepted JSON body. decodeJSON rejects unknown
// fields, so a client typo fails loudly instead of silently exporting the whole
// tenant.
type auditExportJobRequest struct {
	Format string `json:"format"`
	From   string `json:"from"`
	To     string `json:"to"`
}

// auditExportJobResult is the stored result JSON. path is a relative storage key
// (never exposed by the status endpoint); expires_at drives download eligibility.
type auditExportJobResult struct {
	Path      string    `json:"path"`
	SizeBytes int64     `json:"size_bytes"`
	Rows      int       `json:"rows"`
	Format    string    `json:"format"`
	ExpiresAt time.Time `json:"expires_at"`
}

// backgroundJobRecord is one tenant-scoped AUDIT_EXPORT row with its result
// decoded. last_error stays a pointer so "no error" serializes as null.
type backgroundJobRecord struct {
	ID        string
	Status    string
	Attempts  int
	LastError *string
	Result    *auditExportJobResult
	CreatedAt time.Time
}

// auditExportJobResultView is the public result shape: rows/size/format/expiry
// plus a relative download URL while the file is still alive.
type auditExportJobResultView struct {
	Rows        int       `json:"rows"`
	SizeBytes   int64     `json:"size_bytes"`
	Format      string    `json:"format"`
	ExpiresAt   time.Time `json:"expires_at"`
	DownloadURL string    `json:"download_url,omitempty"`
}

// auditExportJobView is the GET /audit-exports/{id} body.
type auditExportJobView struct {
	ID        string                    `json:"id"`
	Status    string                    `json:"status"`
	Attempts  int                       `json:"attempts"`
	LastError *string                   `json:"last_error"`
	Result    *auditExportJobResultView `json:"result"`
	CreatedAt time.Time                 `json:"created_at"`
}

// auditExportJobPayloadFromFilter normalizes validated bounds back to RFC3339.
func auditExportJobPayloadFromFilter(filter auditExportFilter) auditExportJobPayload {
	payload := auditExportJobPayload{Format: filter.Format}
	if filter.From != nil {
		value := filter.From.UTC().Format(time.RFC3339)
		payload.From = &value
	}
	if filter.To != nil {
		value := filter.To.UTC().Format(time.RFC3339)
		payload.To = &value
	}
	return payload
}

// parseAuditExportJobPayload validates a stored payload with the same rules as
// the HTTP query string. A malformed payload fails the job instead of exporting
// an unintended scope.
func parseAuditExportJobPayload(raw json.RawMessage) (auditExportFilter, error) {
	var payload auditExportJobPayload
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return auditExportFilter{}, err
	}
	return parseAuditExportFilterValues(payload.Format, "", stringValue(payload.From), stringValue(payload.To))
}

// stringValue dereferences an optional payload string.
func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// auditExportJobExpiry is the single TTL calculation for the worker and tests.
func auditExportJobExpiry(now time.Time) time.Time {
	return now.UTC().Add(auditExportJobTTL)
}

// auditExportJobGeneratedAt recovers the generation time from expires_at so the
// download filename uses the same date as the synchronous response.
func auditExportJobGeneratedAt(expiresAt time.Time) time.Time {
	return expiresAt.UTC().Add(-auditExportJobTTL)
}

// runAuditExportJob renders the export to disk and returns the stored result.
// It deliberately allows more than the synchronous 5000-row cap, but still caps
// one job at auditExportJobMaxRows so a pathological tenant cannot exhaust the
// worker; one extra row is fetched to detect the overflow.
func (a *App) runAuditExportJob(ctx context.Context, job backgroundJob) (json.RawMessage, error) {
	filter, err := parseAuditExportJobPayload(job.Payload)
	if err != nil {
		return nil, fmt.Errorf("parse audit export payload: %w", err)
	}
	items, err := a.queryAuditExportItems(ctx, job.TenantID, filter, auditExportJobMaxRows+1)
	if err != nil {
		return nil, fmt.Errorf("query audit export events: %w", err)
	}
	if len(items) > auditExportJobMaxRows {
		return nil, fmt.Errorf("export exceeds %d rows; narrow the from/to range", auditExportJobMaxRows)
	}

	var payload []byte
	switch filter.Format {
	case auditExportFormatCSV:
		payload, err = renderAuditExportCSV(items)
	case auditExportFormatJSON:
		payload, err = renderAuditExportJSON(items, filter)
	default:
		err = fmt.Errorf("unsupported audit export format %q", filter.Format)
	}
	if err != nil {
		return nil, fmt.Errorf("render audit export: %w", err)
	}

	key, err := tenantObjectKey(job.TenantID, "exports", job.ID+"."+filter.Format)
	if err != nil {
		return nil, fmt.Errorf("build audit export storage key: %w", err)
	}
	destination, ok := safeStoragePath(a.cfg.StorageDir, key)
	if !ok {
		return nil, errors.New("invalid audit export storage path")
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o750); err != nil {
		return nil, fmt.Errorf("create audit export directory: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(destination), ".export-*")
	if err != nil {
		return nil, fmt.Errorf("create audit export file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(payload); err != nil {
		tmp.Close()
		return nil, fmt.Errorf("write audit export file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return nil, fmt.Errorf("sync audit export file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("close audit export file: %w", err)
	}
	if err := os.Rename(tmpName, destination); err != nil {
		return nil, fmt.Errorf("publish audit export file: %w", err)
	}

	generatedAt := time.Now().UTC()
	result := auditExportJobResult{
		Path:      key,
		SizeBytes: int64(len(payload)),
		Rows:      len(items),
		Format:    filter.Format,
		ExpiresAt: auditExportJobExpiry(generatedAt),
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return nil, fmt.Errorf("encode audit export result: %w", err)
	}
	return encoded, nil
}

// createAuditExportJob handles POST /audit-exports: validate, enqueue, 202.
func (a *App) createAuditExportJob(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	var request auditExportJobRequest
	if err := decodeJSON(w, r, &request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "Provide one JSON object with format and optional RFC3339 from/to.")
		return
	}
	filter, err := parseAuditExportFilterValues(request.Format, "", request.From, request.To)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_audit_export", "Use format csv or json and RFC3339 from/to.")
		return
	}
	payload, err := json.Marshal(auditExportJobPayloadFromFilter(filter))
	if err != nil {
		a.logError(r, "encode audit export job payload failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The export job could not be created.")
		return
	}
	id, err := randomID()
	if err != nil {
		a.logError(r, "create audit export job id failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The export job could not be created.")
		return
	}
	tx, err := a.db.Begin(r.Context())
	if err != nil {
		a.logError(r, "begin audit export job failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The export job could not be created.")
		return
	}
	defer tx.Rollback(r.Context())
	// Cap concurrent async exports per tenant so one account cannot flood the
	// worker queue; the advisory lock closes the check/insert race.
	if _, err := tx.Exec(r.Context(), `SELECT pg_advisory_xact_lock(hashtext($1))`, identity.TenantID); err != nil {
		a.logError(r, "lock audit export quota failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The export job could not be created.")
		return
	}
	var active int
	if err := tx.QueryRow(r.Context(), `SELECT COUNT(*) FROM background_jobs WHERE tenant_id=$1 AND kind='AUDIT_EXPORT' AND status IN ('PENDING','RUNNING')`, identity.TenantID).Scan(&active); err != nil {
		a.logError(r, "count active audit export jobs failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The export job could not be created.")
		return
	}
	if active >= auditExportJobMaxActive {
		writeError(w, http.StatusConflict, "export_limit_reached", "Wait for the current export jobs to finish (at most 3 active).")
		return
	}
	if _, err := tx.Exec(r.Context(), `
		INSERT INTO background_jobs (id, tenant_id, kind, status, payload, max_attempts, created_by)
		VALUES ($1, $2, 'AUDIT_EXPORT', 'PENDING', $3::jsonb, $4, $5)`,
		id, identity.TenantID, string(payload), auditExportJobMaxAttempts, operatorActor(r)); err != nil {
		a.logError(r, "insert audit export job failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The export job could not be created.")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		a.logError(r, "commit audit export job failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The export job could not be created.")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"id":     id,
		"status": backgroundJobStatusPending,
	})
}

// getAuditExportJob handles GET /audit-exports/{id}.
func (a *App) getAuditExportJob(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	record, err := a.loadAuditExportJob(r.Context(), identity.TenantID, chi.URLParam(r, "jobID"))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "export_not_found", "Export job was not found.")
		return
	}
	if err != nil {
		a.logError(r, "load audit export job failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The export job could not be loaded.")
		return
	}
	writeJSON(w, http.StatusOK, a.auditExportJobView(record, time.Now()))
}

// downloadAuditExportJob handles GET /audit-exports/{id}/download.
func (a *App) downloadAuditExportJob(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	record, err := a.loadAuditExportJob(r.Context(), identity.TenantID, chi.URLParam(r, "jobID"))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "export_not_found", "Export file was not found or has expired.")
		return
	}
	if err != nil {
		a.logError(r, "load audit export job for download failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The export file could not be downloaded.")
		return
	}
	if record.Status != auditExportJobDownloadableStatus || record.Result == nil || !time.Now().Before(record.Result.ExpiresAt) {
		writeError(w, http.StatusNotFound, "export_not_found", "Export file was not found or has expired.")
		return
	}
	result := record.Result
	if result.Format != auditExportFormatCSV && result.Format != auditExportFormatJSON {
		writeError(w, http.StatusNotFound, "export_not_found", "Export file was not found or has expired.")
		return
	}
	path, ok := safeStoragePath(a.cfg.StorageDir, result.Path)
	if !ok {
		writeError(w, http.StatusNotFound, "export_not_found", "Export file was not found or has expired.")
		return
	}
	file, err := os.Open(path)
	if err != nil {
		a.logger.Error("open audit export file failed", "job_id", record.ID, "error", err)
		writeError(w, http.StatusNotFound, "export_not_found", "Export file was not found or has expired.")
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.IsDir() {
		writeError(w, http.StatusNotFound, "export_not_found", "Export file was not found or has expired.")
		return
	}

	contentType := "application/json; charset=utf-8"
	if result.Format == auditExportFormatCSV {
		contentType = "text/csv; charset=utf-8"
	}
	fileName := auditExportDownloadFileName(auditExportJobGeneratedAt(result.ExpiresAt), result.Format)
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", `attachment; filename="`+fileName+`"`)
	http.ServeContent(w, r, fileName, info.ModTime(), file)
}

// loadAuditExportJob reads one AUDIT_EXPORT row scoped to the session tenant.
func (a *App) loadAuditExportJob(ctx context.Context, tenantID, jobID string) (backgroundJobRecord, error) {
	record := backgroundJobRecord{}
	var rawResult []byte
	err := a.db.QueryRow(ctx, `
		SELECT id, status, attempts, last_error, result, created_at
		FROM background_jobs
		WHERE id = $1 AND tenant_id = $2 AND kind = 'AUDIT_EXPORT'`, jobID, tenantID).
		Scan(&record.ID, &record.Status, &record.Attempts, &record.LastError, &rawResult, &record.CreatedAt)
	if err != nil {
		return record, err
	}
	a.decodeAuditExportResult(&record, rawResult)
	return record, nil
}

// decodeAuditExportResult tolerates a corrupted result JSON: the status
// endpoint reports FAILED instead of failing with 500.
func (a *App) decodeAuditExportResult(record *backgroundJobRecord, raw []byte) {
	if len(raw) == 0 {
		return
	}
	var result auditExportJobResult
	if err := json.Unmarshal(raw, &result); err != nil {
		a.logger.Error("decode audit export result failed", "job_id", record.ID, "error", err)
		record.Status = backgroundJobStatusFailed
		message := "export result is unreadable"
		record.LastError = &message
		return
	}
	record.Result = &result
}

// listAuditExportJobs returns the tenant's recent asynchronous exports so the
// console can show history after a reload (the job id no longer has to live in
// component state).
func (a *App) listAuditExportJobs(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	limit := 10
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 50 {
			writeError(w, http.StatusBadRequest, "invalid_pagination", "Use a limit between 1 and 50.")
			return
		}
		limit = parsed
	}
	rows, err := a.db.Query(r.Context(), `
		SELECT id, status, attempts, last_error, result, created_at
		FROM background_jobs
		WHERE tenant_id = $1 AND kind = 'AUDIT_EXPORT'
		ORDER BY created_at DESC
		LIMIT $2`, identity.TenantID, limit)
	if err != nil {
		a.logError(r, "list audit export jobs failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Export jobs could not be loaded.")
		return
	}
	defer rows.Close()
	now := time.Now()
	items := make([]auditExportJobView, 0, limit)
	for rows.Next() {
		record := backgroundJobRecord{}
		var rawResult []byte
		if err := rows.Scan(&record.ID, &record.Status, &record.Attempts, &record.LastError, &rawResult, &record.CreatedAt); err != nil {
			a.logError(r, "scan audit export job failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "Export jobs could not be loaded.")
			return
		}
		a.decodeAuditExportResult(&record, rawResult)
		items = append(items, a.auditExportJobView(record, now))
	}
	if err := rows.Err(); err != nil {
		a.logError(r, "iterate audit export jobs failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Export jobs could not be loaded.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "limit": limit})
}

// cancelAuditExportJob handles DELETE /audit-exports/{id}. Only a PENDING job
// can be cancelled; RUNNING/terminal jobs return 409 so the operator does not
// think a running export was stopped.
func (a *App) cancelAuditExportJob(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	jobID := chi.URLParam(r, "jobID")
	tag, err := a.db.Exec(r.Context(), `UPDATE background_jobs SET status='FAILED', last_error='cancelled by operator', updated_at=NOW() WHERE id=$1 AND tenant_id=$2 AND kind='AUDIT_EXPORT' AND status='PENDING'`, jobID, identity.TenantID)
	if err != nil {
		a.logError(r, "cancel audit export job failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The export job could not be cancelled.")
		return
	}
	if tag.RowsAffected() == 0 {
		var status string
		err := a.db.QueryRow(r.Context(), `SELECT status FROM background_jobs WHERE id=$1 AND tenant_id=$2 AND kind='AUDIT_EXPORT'`, jobID, identity.TenantID).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "export_not_found", "Export job was not found.")
			return
		}
		if err != nil {
			a.logError(r, "load audit export job for cancel failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "The export job could not be cancelled.")
			return
		}
		writeError(w, http.StatusConflict, "export_not_cancellable", "Only a pending export job can be cancelled.")
		return
	}
	a.recordOperatorAuditTyped(r, identity.TenantID, "AUDIT_EXPORT_CANCELLED", "audit_export", jobID, identity.Username)
	writeJSON(w, http.StatusOK, map[string]any{"status": "FAILED", "cancelled": true})
}

// auditExportJobView builds the public status body. download_url is only present
// for a DONE job whose file has not expired.
func (a *App) auditExportJobView(record backgroundJobRecord, now time.Time) auditExportJobView {
	view := auditExportJobView{
		ID:        record.ID,
		Status:    record.Status,
		Attempts:  record.Attempts,
		LastError: record.LastError,
		CreatedAt: record.CreatedAt,
	}
	if record.Status != auditExportJobDownloadableStatus || record.Result == nil {
		return view
	}
	result := record.Result
	resultView := &auditExportJobResultView{
		Rows:      result.Rows,
		SizeBytes: result.SizeBytes,
		Format:    result.Format,
		ExpiresAt: result.ExpiresAt,
	}
	if now.Before(result.ExpiresAt) {
		resultView.DownloadURL = fmt.Sprintf("/api/v1/%s/audit-exports/%s/download", a.cfg.OperatorAPIPath, record.ID)
	}
	view.Result = resultView
	return view
}

// mountOperatorAuditJobRoutes registers the asynchronous audit export routes.
// The Lead calls it inside the operator sub-router in app.go (the group that
// already has a.requireOperator), next to mountOperatorAuditExportRoutes:
//
//	a.mountOperatorAuditJobRoutes(r)
//
// Final paths: POST /api/v1/cp-7f3c/audit-exports,
// GET /api/v1/cp-7f3c/audit-exports/{jobID},
// GET /api/v1/cp-7f3c/audit-exports/{jobID}/download
func (a *App) mountOperatorAuditJobRoutes(r chi.Router) {
	r.With(a.requirePermission(permissionAuditRead)).Get("/audit-exports", a.listAuditExportJobs)
	r.With(a.requirePermission(permissionAuditRead)).Post("/audit-exports", a.createAuditExportJob)
	r.With(a.requirePermission(permissionAuditRead)).Get("/audit-exports/{jobID}", a.getAuditExportJob)
	r.With(a.requirePermission(permissionAuditRead)).Delete("/audit-exports/{jobID}", a.cancelAuditExportJob)
	r.With(a.requirePermission(permissionAuditRead)).Get("/audit-exports/{jobID}/download", a.downloadAuditExportJob)
}
