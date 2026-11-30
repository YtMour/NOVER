package api

import (
	"bytes"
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
	filter := auditExportFilter{Format: auditExportFormatCSV, Limit: auditExportDefaultLimit}

	if value := strings.TrimSpace(query.Get("format")); value != "" {
		switch normalized := strings.ToLower(value); normalized {
		case auditExportFormatCSV, auditExportFormatJSON:
			filter.Format = normalized
		default:
			return auditExportFilter{}, errInvalidAuditExport
		}
	}

	if value := strings.TrimSpace(query.Get("limit")); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 1 || parsed > auditExportMaxLimit {
			return auditExportFilter{}, errInvalidAuditExport
		}
		filter.Limit = parsed
	}

	from, err := parseAuditExportBoundary(query.Get("from"))
	if err != nil {
		return auditExportFilter{}, errInvalidAuditExport
	}
	to, err := parseAuditExportBoundary(query.Get("to"))
	if err != nil {
		return auditExportFilter{}, errInvalidAuditExport
	}
	if from != nil && to != nil && from.After(*to) {
		return auditExportFilter{}, errInvalidAuditExport
	}
	filter.From = from
	filter.To = to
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

// writeAuditExportCSV writes the header plus one row per event. encoding/csv
// provides platform-independent quoting, so commas, quotes, and newlines inside
// actor/action/metadata values cannot shift columns.
func writeAuditExportCSV(w http.ResponseWriter, items []auditExportItem, generatedAt time.Time) error {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="audit-events-`+generatedAt.UTC().Format("20060102")+`.csv"`)
	w.WriteHeader(http.StatusOK)
	writer := csv.NewWriter(w)
	if err := writer.Write(auditExportCSVHeader); err != nil {
		return err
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
			return err
		}
	}
	writer.Flush()
	return writer.Error()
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

	rows, err := a.db.Query(r.Context(), `
		SELECT id, actor, action, resource_type, resource_id, metadata_json, created_at
		FROM admin_events
		WHERE tenant_id=$1
		  AND ($2::timestamptz IS NULL OR created_at >= $2)
		  AND ($3::timestamptz IS NULL OR created_at <= $3)
		ORDER BY created_at DESC, id DESC
		LIMIT $4`, identity.TenantID, filter.From, filter.To, filter.Limit)
	if err != nil {
		a.logError(r, "list audit export events failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Audit events could not be exported.")
		return
	}
	defer rows.Close()

	items := make([]auditExportItem, 0)
	for rows.Next() {
		var item auditExportItem
		var metadata []byte
		if err := rows.Scan(&item.ID, &item.Actor, &item.Action, &item.ResourceType, &item.ResourceID, &metadata, &item.CreatedAt); err != nil {
			a.logError(r, "scan audit export event failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "Audit events could not be exported.")
			return
		}
		if len(metadata) == 0 {
			metadata = []byte("{}")
		}
		item.Metadata = json.RawMessage(metadata)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		a.logError(r, "iterate audit export events failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Audit events could not be exported.")
		return
	}

	if filter.Format == auditExportFormatJSON {
		writeJSON(w, http.StatusOK, map[string]any{
			"items": items,
			"total": len(items),
			"from":  auditExportBoundaryValue(filter.From),
			"to":    auditExportBoundaryValue(filter.To),
		})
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
