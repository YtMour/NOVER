package api

import (
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestParseAuditExportFilter locks the query contract for the audit export
// endpoint: csv is the default, only csv/json are accepted, limit defaults to
// 1000 and caps at 5000, and from/to must be RFC3339 with from <= to.
func TestParseAuditExportFilter(t *testing.T) {
	from := time.Date(2026, 11, 1, 8, 30, 0, 0, time.FixedZone("CST", 8*3600))
	to := time.Date(2026, 11, 30, 23, 59, 59, 0, time.FixedZone("CST", 8*3600))

	tests := []struct {
		name     string
		query    string
		want     auditExportFilter
		wantErr  bool
		wantFrom string
		wantTo   string
	}{
		{
			name:  "defaults",
			query: "",
			want:  auditExportFilter{Format: auditExportFormatCSV, Limit: auditExportDefaultLimit},
		},
		{
			name:  "explicit csv and limit",
			query: "?format=csv&limit=50",
			want:  auditExportFilter{Format: auditExportFormatCSV, Limit: 50},
		},
		{
			name:  "json format default limit",
			query: "?format=json",
			want:  auditExportFilter{Format: auditExportFormatJSON, Limit: auditExportDefaultLimit},
		},
		{
			name:  "format is case insensitive",
			query: "?format=JSON",
			want:  auditExportFilter{Format: auditExportFormatJSON, Limit: auditExportDefaultLimit},
		},
		{
			name:  "limit bounds are inclusive",
			query: "?limit=1",
			want:  auditExportFilter{Format: auditExportFormatCSV, Limit: 1},
		},
		{
			name:  "max limit",
			query: "?limit=5000",
			want:  auditExportFilter{Format: auditExportFormatCSV, Limit: 5000},
		},
		{
			name:    "limit over maximum",
			query:   "?limit=5001",
			wantErr: true,
		},
		{
			name:    "limit zero",
			query:   "?limit=0",
			wantErr: true,
		},
		{
			name:    "limit not a number",
			query:   "?limit=ten",
			wantErr: true,
		},
		{
			name:    "unknown format",
			query:   "?format=xml",
			wantErr: true,
		},
		{
			name:    "from is not RFC3339",
			query:   "?from=2026-11-01",
			wantErr: true,
		},
		{
			name:    "to is not RFC3339",
			query:   "?to=2026-11-30T00:00:00",
			wantErr: true,
		},
		{
			name:    "from after to",
			query:   "?from=2026-11-30T00:00:00Z&to=2026-11-01T00:00:00Z",
			wantErr: true,
		},
		{
			name:     "valid bounds normalized to UTC",
			query:    "?" + url.Values{"from": {from.Format(time.RFC3339)}, "to": {to.Format(time.RFC3339)}, "format": {"json"}}.Encode(),
			want:     auditExportFilter{Format: auditExportFormatJSON, Limit: auditExportDefaultLimit},
			wantFrom: "2026-11-01T00:30:00Z",
			wantTo:   "2026-11-30T15:59:59Z",
		},
		{
			name:     "equal bounds are allowed",
			query:    "?from=2026-11-01T00:00:00Z&to=2026-11-01T00:00:00Z",
			want:     auditExportFilter{Format: auditExportFormatCSV, Limit: auditExportDefaultLimit},
			wantFrom: "2026-11-01T00:00:00Z",
			wantTo:   "2026-11-01T00:00:00Z",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/audit-events/export"+test.query, nil)
			filter, err := parseAuditExportFilter(request)
			if test.wantErr {
				if err == nil {
					t.Fatalf("parseAuditExportFilter(%q) = %#v, want error", test.query, filter)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseAuditExportFilter(%q) error: %v", test.query, err)
			}
			if filter.Format != test.want.Format || filter.Limit != test.want.Limit {
				t.Fatalf("parseAuditExportFilter(%q) = %#v, want %#v", test.query, filter, test.want)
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

// TestCompactAuditMetadata checks that stored jsonb is emitted as compact JSON
// and that empty or corrupt values fall back to an empty object.
func TestCompactAuditMetadata(t *testing.T) {
	tests := []struct {
		name string
		raw  json.RawMessage
		want string
	}{
		{name: "empty", raw: nil, want: "{}"},
		{name: "blank", raw: json.RawMessage("   "), want: "{}"},
		{name: "compact stays compact", raw: json.RawMessage(`{"status":"REFUNDED"}`), want: `{"status":"REFUNDED"}`},
		{name: "whitespace removed", raw: json.RawMessage("{\n  \"a\": 1,\n  \"b\": [1, 2]\n}"), want: `{"a":1,"b":[1,2]}`},
		{name: "corrupt value", raw: json.RawMessage("{not json"), want: "{}"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := compactAuditMetadata(test.raw); got != test.want {
				t.Fatalf("compactAuditMetadata(%q) = %q, want %q", test.raw, got, test.want)
			}
		})
	}
}

// TestWriteAuditExportCSV covers the CSV contract: header row, one row per
// event, RFC3339 timestamps, compact metadata, encoding/csv escaping, and the
// attachment filename based on the generation date.
func TestWriteAuditExportCSV(t *testing.T) {
	generatedAt := time.Date(2026, 11, 30, 16, 26, 20, 0, time.FixedZone("CST", 8*3600))
	items := []auditExportItem{
		{
			ID:           "evt-1",
			Actor:        "admin",
			Action:       "REFUND",
			ResourceType: "redeem_code",
			ResourceID:   "code-1",
			Metadata:     json.RawMessage(`{ "status": "REFUNDED", "reason": "buyer asked, twice" }`),
			CreatedAt:    time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC),
		},
		{
			ID:           "evt-2",
			Actor:        "运营, \"值班\"",
			Action:       "TICKET_REPLIED",
			ResourceType: "support_ticket",
			ResourceID:   "ticket-1",
			Metadata:     json.RawMessage(`{"body":"line one\nline two"}`),
			CreatedAt:    time.Date(2026, 11, 30, 7, 0, 0, 0, time.UTC),
		},
	}

	recorder := httptest.NewRecorder()
	if err := writeAuditExportCSV(recorder, items, generatedAt); err != nil {
		t.Fatalf("writeAuditExportCSV: %v", err)
	}
	if got := recorder.Header().Get("Content-Type"); got != "text/csv; charset=utf-8" {
		t.Fatalf("content type = %q", got)
	}
	if got, want := recorder.Header().Get("Content-Disposition"), `attachment; filename="audit-events-20261130.csv"`; got != want {
		t.Fatalf("content disposition = %q, want %q", got, want)
	}

	records, err := csv.NewReader(strings.NewReader(recorder.Body.String())).ReadAll()
	if err != nil {
		t.Fatalf("parse csv output: %v", err)
	}
	if len(records) != len(items)+1 {
		t.Fatalf("csv row count = %d, want %d", len(records), len(items)+1)
	}
	wantHeader := []string{"created_at", "actor", "action", "resource_type", "resource_id", "metadata_json"}
	for index, column := range wantHeader {
		if records[0][index] != column {
			t.Fatalf("header[%d] = %q, want %q", index, records[0][index], column)
		}
	}
	if records[1][0] != "2026-11-30T08:00:00Z" || records[1][5] != `{"status":"REFUNDED","reason":"buyer asked, twice"}` {
		t.Fatalf("first row = %#v", records[1])
	}
	// Commas, quotes and newlines survive because encoding/csv quotes them.
	if records[2][1] != `运营, "值班"` || records[2][5] != `{"body":"line one\nline two"}` {
		t.Fatalf("escaped row = %#v", records[2])
	}
}

// TestAuditExportBoundaryValue keeps the JSON envelope stable: absent bounds are
// null, present bounds are RFC3339 in UTC.
func TestAuditExportBoundaryValue(t *testing.T) {
	if value := auditExportBoundaryValue(nil); value != nil {
		t.Fatalf("nil bound = %#v, want nil", value)
	}
	bound := time.Date(2026, 11, 30, 16, 26, 20, 0, time.FixedZone("CST", 8*3600))
	if value := auditExportBoundaryValue(&bound); value != "2026-11-30T08:26:20Z" {
		t.Fatalf("bound = %#v", value)
	}
}
