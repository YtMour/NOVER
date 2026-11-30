package api

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/YtMour/NOVER/server/internal/config"
)

// TestParseAuditExportJobPayload locks the asynchronous payload contract to the
// synchronous filter rules: csv is the default, only csv/json are accepted,
// from/to are RFC3339 with from <= to, and unknown fields are rejected instead
// of silently widening the export scope.
func TestParseAuditExportJobPayload(t *testing.T) {
	tests := []struct {
		name     string
		payload  string
		want     auditExportFilter
		wantErr  bool
		wantFrom string
		wantTo   string
	}{
		{
			name:    "format only",
			payload: `{"format":"csv"}`,
			want:    auditExportFilter{Format: auditExportFormatCSV, Limit: auditExportDefaultLimit},
		},
		{
			name:    "empty object means csv",
			payload: `{}`,
			want:    auditExportFilter{Format: auditExportFormatCSV, Limit: auditExportDefaultLimit},
		},
		{
			name:    "json format",
			payload: `{"format":"JSON"}`,
			want:    auditExportFilter{Format: auditExportFormatJSON, Limit: auditExportDefaultLimit},
		},
		{
			name:     "bounds normalized to UTC",
			payload:  `{"format":"json","from":"2026-11-01T08:30:00+08:00","to":"2026-11-30T23:59:59Z"}`,
			want:     auditExportFilter{Format: auditExportFormatJSON, Limit: auditExportDefaultLimit},
			wantFrom: "2026-11-01T00:30:00Z",
			wantTo:   "2026-11-30T23:59:59Z",
		},
		{
			name:    "unknown format",
			payload: `{"format":"xml"}`,
			wantErr: true,
		},
		{
			name:    "from is not RFC3339",
			payload: `{"format":"csv","from":"2026-11-01"}`,
			wantErr: true,
		},
		{
			name:    "from after to",
			payload: `{"format":"csv","from":"2026-11-30T00:00:00Z","to":"2026-11-01T00:00:00Z"}`,
			wantErr: true,
		},
		{
			name:    "unknown field is rejected",
			payload: `{"format":"csv","tenant_id":"other"}`,
			wantErr: true,
		},
		{
			name:    "not JSON",
			payload: `{"format":`,
			wantErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			filter, err := parseAuditExportJobPayload(json.RawMessage(test.payload))
			if test.wantErr {
				if err == nil {
					t.Fatalf("parseAuditExportJobPayload(%s) = %#v, want error", test.payload, filter)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseAuditExportJobPayload(%s) error: %v", test.payload, err)
			}
			if filter.Format != test.want.Format || filter.Limit != test.want.Limit {
				t.Fatalf("filter = %#v, want %#v", filter, test.want)
			}
			if test.wantFrom != "" {
				if filter.From == nil || filter.From.Format(time.RFC3339) != test.wantFrom {
					t.Fatalf("from = %v, want %s", filter.From, test.wantFrom)
				}
			} else if filter.From != nil {
				t.Fatalf("from = %v, want nil", filter.From)
			}
			if test.wantTo != "" {
				if filter.To == nil || filter.To.Format(time.RFC3339) != test.wantTo {
					t.Fatalf("to = %v, want %s", filter.To, test.wantTo)
				}
			} else if filter.To != nil {
				t.Fatalf("to = %v, want nil", filter.To)
			}
		})
	}
}

// TestAuditExportJobPayloadRoundTrip proves the stored payload reproduces the
// validated filter, so the worker exports exactly what the request asked for.
func TestAuditExportJobPayloadRoundTrip(t *testing.T) {
	from := time.Date(2026, 11, 1, 8, 30, 0, 0, time.FixedZone("CST", 8*3600))
	to := time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC)
	filter := auditExportFilter{Format: auditExportFormatJSON, From: &from, To: &to, Limit: auditExportDefaultLimit}

	encoded, err := json.Marshal(auditExportJobPayloadFromFilter(filter))
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	decoded, err := parseAuditExportJobPayload(encoded)
	if err != nil {
		t.Fatalf("parse stored payload: %v", err)
	}
	if decoded.Format != filter.Format {
		t.Fatalf("format = %q, want %q", decoded.Format, filter.Format)
	}
	if decoded.From == nil || decoded.From.Format(time.RFC3339) != "2026-11-01T00:30:00Z" {
		t.Fatalf("from = %v", decoded.From)
	}
	if decoded.To == nil || decoded.To.Format(time.RFC3339) != "2026-11-30T23:59:59Z" {
		t.Fatalf("to = %v", decoded.To)
	}
}

// TestAuditExportDownloadFileName keeps the background download name identical
// to the synchronous one: audit-events-YYYYMMDD.<ext> in UTC.
func TestAuditExportDownloadFileName(t *testing.T) {
	generatedAt := time.Date(2026, 11, 30, 16, 26, 20, 0, time.FixedZone("CST", 8*3600))
	if got := auditExportDownloadFileName(generatedAt, auditExportFormatCSV); got != "audit-events-20261130.csv" {
		t.Fatalf("csv file name = %q", got)
	}
	if got := auditExportDownloadFileName(generatedAt, auditExportFormatJSON); got != "audit-events-20261130.json" {
		t.Fatalf("json file name = %q", got)
	}
}

// TestAuditExportJobExpiry pins the 24h lifetime and its inverse used for the
// download filename date.
func TestAuditExportJobExpiry(t *testing.T) {
	now := time.Date(2026, 11, 30, 16, 26, 20, 0, time.FixedZone("CST", 8*3600))
	expiresAt := auditExportJobExpiry(now)
	want := time.Date(2026, 12, 1, 8, 26, 20, 0, time.UTC)
	if !expiresAt.Equal(want) {
		t.Fatalf("expiry = %s, want %s", expiresAt, want)
	}
	if expiresAt.Location() != time.UTC {
		t.Fatalf("expiry location = %s, want UTC", expiresAt.Location())
	}
	if generatedAt := auditExportJobGeneratedAt(expiresAt); !generatedAt.Equal(want.Add(-auditExportJobTTL)) {
		t.Fatalf("generated at = %s", generatedAt)
	}
}

// TestBackgroundJobRetryDelay documents the retry schedule used when a job
// attempt fails below max_attempts.
func TestBackgroundJobRetryDelay(t *testing.T) {
	tests := []struct {
		attempts int
		want     time.Duration
	}{
		{attempts: 1, want: 30 * time.Second},
		{attempts: 2, want: time.Minute},
		{attempts: 3, want: 2 * time.Minute},
		{attempts: 6, want: 10 * time.Minute},
		{attempts: 12, want: 10 * time.Minute},
	}
	for _, test := range tests {
		if got := backgroundJobRetryDelay(test.attempts); got != test.want {
			t.Fatalf("backgroundJobRetryDelay(%d) = %s, want %s", test.attempts, got, test.want)
		}
	}
}

// TestAuditExportJobView covers the status body: download_url appears only for a
// live DONE job, expired results keep metadata without a URL, and last_error is
// surfaced for FAILED jobs.
func TestAuditExportJobView(t *testing.T) {
	app := &App{cfg: config.Config{OperatorAPIPath: "cp-7f3c"}}
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	expiredAt := now.Add(-time.Minute)
	liveAt := now.Add(time.Hour)

	live := backgroundJobRecord{
		ID:       "job-1",
		Status:   backgroundJobStatusDone,
		Attempts: 1,
		Result:   &auditExportJobResult{Path: "tenants/t1/exports/job-1.csv", SizeBytes: 128, Rows: 3, Format: auditExportFormatCSV, ExpiresAt: liveAt},
	}
	view := app.auditExportJobView(live, now)
	if view.Result == nil || view.Result.DownloadURL != "/api/v1/cp-7f3c/audit-exports/job-1/download" {
		t.Fatalf("live view = %#v", view)
	}
	if view.Result.Rows != 3 || view.Result.SizeBytes != 128 || view.Result.Format != auditExportFormatCSV {
		t.Fatalf("live result = %#v", view.Result)
	}

	expired := live
	expired.Result = &auditExportJobResult{Path: "tenants/t1/exports/job-2.csv", SizeBytes: 32, Rows: 1, Format: auditExportFormatCSV, ExpiresAt: expiredAt}
	view = app.auditExportJobView(expired, now)
	if view.Result == nil || view.Result.DownloadURL != "" {
		t.Fatalf("expired view = %#v", view)
	}

	failure := "boom"
	failed := backgroundJobRecord{ID: "job-3", Status: backgroundJobStatusFailed, Attempts: 3, LastError: &failure}
	view = app.auditExportJobView(failed, now)
	if view.Result != nil {
		t.Fatalf("failed result = %#v, want nil", view.Result)
	}
	if view.LastError == nil || *view.LastError != failure {
		t.Fatalf("failed last_error = %v", view.LastError)
	}

	pending := backgroundJobRecord{ID: "job-4", Status: backgroundJobStatusPending}
	if view := app.auditExportJobView(pending, now); view.Result != nil || view.LastError != nil {
		t.Fatalf("pending view = %#v", view)
	}
}
