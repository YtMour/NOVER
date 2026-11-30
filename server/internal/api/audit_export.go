package api

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// Audit export (v0.8.0, B line).
//
// One read-only operator endpoint downloads the tenant's audit trail either as
// a spreadsheet-friendly CSV or as JSON. Both formats share the same query:
// tenant from the verified operator session, optional RFC3339 from/to bounds,
// newest first, and a hard row cap. The tenant is never taken from the request,
// so an operator can never export another tenant's events.

const (
	auditExportFormatCSV  = "csv"
	auditExportFormatJSON = "json"

	auditExportDefaultLimit = 1000
	auditExportMaxLimit     = 5000
)

// errInvalidAuditExport is the single parse failure sentinel; the handler turns
// it into 400 invalid_audit_export so clients get one stable error code.
var errInvalidAuditExport = errors.New("invalid audit export filter")

// auditExportFilter is the validated form of format/from/to/limit.
type auditExportFilter struct {
	Format string
	From   *time.Time
	To     *time.Time
	Limit  int
}

// auditExportItem is one exported event. Metadata stays raw so the compact JSON
// written to CSV is byte-for-byte the stored jsonb value instead of a re-marshal.
type auditExportItem struct {
	ID           string          `json:"id"`
	Actor        string          `json:"actor"`
	Action       string          `json:"action"`
	ResourceType string          `json:"resource_type"`
	ResourceID   string          `json:"resource_id"`
	Metadata     json.RawMessage `json:"metadata"`
	CreatedAt    time.Time       `json:"created_at"`
}

// auditExportCSVHeader is the documented first CSV row. Keep it in sync with
// docs and with the console export helper.
var auditExportCSVHeader = []string{"created_at", "actor", "action", "resource_type", "resource_id", "metadata_json"}

// parseAuditExportFilter validates the query string. Empty format means csv,
// empty limit means 1000, and from/to must be RFC3339; from must not be after to.
func parseAuditExportFilter(r *http.Request) (auditExportFilter, error) {
	query := r.URL.Query()
	return parseAuditExportFilterValues(query.Get("format"), query.Get("limit"), query.Get("from"), query.Get("to"))
}

// parseAuditExportFilterValues is the shared validator behind both the
// synchronous query string and the asynchronous job payload. Keeping one
// function means the background export accepts exactly the same format and
// boundary values as GET /audit-events/export, and an empty limit falls back to
// the documented default instead of meaning "no limit" (the worker asks for no
// limit explicitly when it queries).
func parseAuditExportFilterValues(format, limit, from, to string) (auditExportFilter, error) {
	filter := auditExportFilter{Format: auditExportFormatCSV, Limit: auditExportDefaultLimit}

	if value := strings.TrimSpace(format); value != "" {
		switch normalized := strings.ToLower(value); normalized {
		case auditExportFormatCSV, auditExportFormatJSON:
			filter.Format = normalized
		default:
			return auditExportFilter{}, errInvalidAuditExport
		}
	}

	if value := strings.TrimSpace(limit); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 1 || parsed > auditExportMaxLimit {
			return auditExportFilter{}, errInvalidAuditExport
		}
		filter.Limit = parsed
	}

	fromBound, err := parseAuditExportBoundary(from)
	if err != nil {
		return auditExportFilter{}, errInvalidAuditExport
	}
	toBound, err := parseAuditExportBoundary(to)
	if err != nil {
		return auditExportFilter{}, errInvalidAuditExport
	}
	if fromBound != nil && toBound != nil && fromBound.After(*toBound) {
		return auditExportFilter{}, errInvalidAuditExport
	}
	filter.From = fromBound
	filter.To = toBound
	return filter, nil
}

// parseAuditExportBoundary parses one optional RFC3339 timestamp. The value is
// normalized to UTC so the filename and the stored rows agree on one zone.
func parseAuditExportBoundary(value string) (*time.Time, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return nil, nil
	}
	parsed, err := time.Parse(time.RFC3339, trimmed)
	if err != nil {
		return nil, err
	}
	normalized := parsed.UTC()
	return &normalized, nil
}

// auditExportBoundaryValue renders a bound for the JSON envelope: RFC3339 or
// null, never an empty string, so clients can distinguish "no bound" from a
// malformed value they would have been rejected for anyway.
func auditExportBoundaryValue(value *time.Time) any {
	if value == nil {
		return nil
	}
	return value.UTC().Format(time.RFC3339)
}

// compactAuditMetadata normalizes stored jsonb into compact JSON. Empty or
// corrupt values degrade to "{}" instead of breaking the whole export.
func compactAuditMetadata(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "{}"
	}
	var buffer bytes.Buffer
	if err := json.Compact(&buffer, trimmed); err != nil {
		return "{}"
	}
	return buffer.String()
}

// auditExportDownloadFileName is the one naming rule for both the synchronous
// response header and the background file download. Keep it date-based so an
// operator sees which day an export belongs to, independent of job ids.
func auditExportDownloadFileName(generatedAt time.Time, format string) string {
	return "audit-events-" + generatedAt.UTC().Format("20060102") + "." + format
}

// renderAuditExportCSV builds the same bytes the synchronous download streams:
// header plus one row per event, with encoding/csv handling quoting so commas,
// quotes, and newlines inside values cannot shift columns. The background job
// writes these bytes to disk verbatim.
func renderAuditExportCSV(items []auditExportItem) ([]byte, error) {
	var buffer bytes.Buffer
	writer := csv.NewWriter(&buffer)
	if err := writer.Write(auditExportCSVHeader); err != nil {
		return nil, err
	}
	for _, item := range items {
		record := []string{
			item.CreatedAt.UTC().Format(time.RFC3339),
			item.Actor,
			item.Action,
			item.ResourceType,
			item.ResourceID,
			compactAuditMetadata(item.Metadata),
		}
		if err := writer.Write(record); err != nil {
			return nil, err
		}
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// writeAuditExportCSV streams the synchronous CSV response. Headers are written
// before the body is rendered so the status line cannot change mid-response,
// preserving the v0.8.0 contract exactly.
func writeAuditExportCSV(w http.ResponseWriter, items []auditExportItem, generatedAt time.Time) error {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+auditExportDownloadFileName(generatedAt, auditExportFormatCSV)+`"`)
	w.WriteHeader(http.StatusOK)
	payload, err := renderAuditExportCSV(items)
	if err != nil {
		return err
	}
	_, err = w.Write(payload)
	return err
}

// auditExportJSONEnvelope is the JSON download body shared by the synchronous
// endpoint and the background job: items newest first, total, and the normalized
// bounds (null when absent).
func auditExportJSONEnvelope(items []auditExportItem, filter auditExportFilter) map[string]any {
	return map[string]any{
		"items": items,
		"total": len(items),
		"from":  auditExportBoundaryValue(filter.From),
		"to":    auditExportBoundaryValue(filter.To),
	}
}

// renderAuditExportJSON is the file variant of the JSON envelope. json.Marshal
// sorts map keys, so the file and the HTTP response agree on field order.
func renderAuditExportJSON(items []auditExportItem, filter auditExportFilter) ([]byte, error) {
	payload, err := json.Marshal(auditExportJSONEnvelope(items, filter))
	if err != nil {
		return nil, err
	}
	return append(payload, '\n'), nil
}

// queryAuditExportItems is the single tenant-scoped audit query. limit <= 0
// means "no cap" (used by background jobs); the synchronous endpoint passes the
// validated filter limit. tenant_id is always the session tenant.
func (a *App) queryAuditExportItems(ctx context.Context, tenantID string, filter auditExportFilter, limit int) ([]auditExportItem, error) {
	rows, err := a.db.Query(ctx, `
		SELECT id, actor, action, resource_type, resource_id, metadata_json, created_at
		FROM admin_events
		WHERE tenant_id=$1
		  AND ($2::timestamptz IS NULL OR created_at >= $2)
		  AND ($3::timestamptz IS NULL OR created_at <= $3)
		ORDER BY created_at DESC, id DESC
		LIMIT NULLIF($4, 0)`, tenantID, filter.From, filter.To, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]auditExportItem, 0)
	for rows.Next() {
		var item auditExportItem
		var metadata []byte
		if err := rows.Scan(&item.ID, &item.Actor, &item.Action, &item.ResourceType, &item.ResourceID, &metadata, &item.CreatedAt); err != nil {
			return nil, err
		}
		if len(metadata) == 0 {
			metadata = []byte("{}")
		}
		item.Metadata = json.RawMessage(metadata)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

// exportAuditEvents handles GET /audit-events/export. The query is bounded by
// the session tenant, ordered newest first, and capped by limit; other tenants
// are invisible even when their ids are guessed.
func (a *App) exportAuditEvents(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	filter, err := parseAuditExportFilter(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_audit_export", "Use format csv or json, RFC3339 from/to, and a limit between 1 and 5000.")
		return
	}

	items, err := a.queryAuditExportItems(r.Context(), identity.TenantID, filter, filter.Limit)
	if err != nil {
		a.logError(r, "query audit export events failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Audit events could not be exported.")
		return
	}

	if filter.Format == auditExportFormatJSON {
		writeJSON(w, http.StatusOK, auditExportJSONEnvelope(items, filter))
		return
	}
	if err := writeAuditExportCSV(w, items, time.Now()); err != nil {
		// Headers and rows may already be on the wire; only the server log can
		// record the failure, and the client sees a truncated download.
		a.logError(r, "write audit export csv failed", err)
	}
}

// mountOperatorAuditExportRoutes registers the audit export endpoint. The Lead
// calls it inside the operator sub-router in app.go (the group that already has
// a.requireOperator), next to the existing audit-events list route:
//
//	a.mountOperatorAuditExportRoutes(r)
//
// Final path: GET /api/v1/cp-7f3c/audit-events/export
func (a *App) mountOperatorAuditExportRoutes(r chi.Router) {
	r.With(a.requirePermission(permissionAuditRead)).Get("/audit-events/export", a.exportAuditEvents)
}
