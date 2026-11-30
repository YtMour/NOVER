package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/jackc/pgx/v5"
)

// Download traceability: every ticket carries a buyer-visible marker and every
// download event records that marker plus the request id. Support can then
// answer "did this buyer really download, and when" with the code the buyer
// reads on the delivery page, without ever handling the ticket token.

const (
	downloadMarkerPrefix = "NV"
	downloadMarkerHexLen = 20
)

// newDownloadMarker derives the trace code for one ticket:
// "NV" + the first 20 hex characters of
// HMAC-SHA256(access token key, entitlement|asset|ticket|nanoseconds).
// The marker is stable for the same inputs, cannot be reversed into the ticket
// token, and stays short enough to read over support chat.
func newDownloadMarker(secret []byte, entitlementID, assetID, ticketID string, issuedAt time.Time) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = fmt.Fprintf(mac, "%s|%s|%s|%d", entitlementID, assetID, ticketID, issuedAt.UnixNano())
	digest := hex.EncodeToString(mac.Sum(nil))
	if len(digest) < downloadMarkerHexLen {
		digest = digest + strings.Repeat("0", downloadMarkerHexLen-len(digest))
	}
	return downloadMarkerPrefix + digest[:downloadMarkerHexLen]
}

// normalizeDownloadMarker keeps markers comparable when an operator pastes the
// code from a chat window with different casing or stray spaces.
func normalizeDownloadMarker(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}
	if len(trimmed) > 2 && strings.EqualFold(trimmed[:2], downloadMarkerPrefix) {
		return downloadMarkerPrefix + strings.ToLower(trimmed[2:])
	}
	return strings.ToLower(trimmed)
}

// parseDownloadHistoryPagination applies the buyer history bounds: 1-50 rows.
func parseDownloadHistoryPagination(r *http.Request) (limit, offset int, err error) {
	return parsePagination(r, 20, 50)
}

// parseDownloadTraceFilter validates the operator trace filters. Both are exact
// matches; long values are rejected instead of silently truncated.
func parseDownloadTraceFilter(r *http.Request) (marker, entitlementID string, err error) {
	query := r.URL.Query()
	marker = normalizeDownloadMarker(query.Get("marker"))
	entitlementID = strings.TrimSpace(query.Get("entitlement_id"))
	if len(marker) > 64 || len(entitlementID) > 64 {
		return "", "", errors.New("download trace filter is too long")
	}
	return marker, entitlementID, nil
}

// recordDownloadEvent writes one download event for a ticket. Failures to
// record must not block the actual file response, so callers log and continue.
func (a *App) recordDownloadEvent(r *http.Request, tenantID, entitlementID, assetID, marker, result string) error {
	eventID, err := randomID()
	if err != nil {
		return err
	}
	_, err = a.db.Exec(r.Context(), `INSERT INTO download_events (id, tenant_id, entitlement_id, asset_id, result, marker, request_id) VALUES ($1, $2, $3, $4, $5, $6, $7)`, eventID, tenantID, entitlementID, assetID, result, marker, middleware.GetReqID(r.Context()))
	return err
}

type downloadRecord struct {
	ID             string    `json:"id"`
	Marker         string    `json:"marker"`
	FileName       string    `json:"file_name"`
	ReleaseVersion string    `json:"release_version"`
	Result         string    `json:"result"`
	CreatedAt      time.Time `json:"created_at"`
}

type operatorDownloadRecord struct {
	downloadRecord
	EntitlementID string `json:"entitlement_id"`
	AssetID       string `json:"asset_id"`
	RequestID     string `json:"request_id"`
}

// buyerDownloadHistory lists the recent downloads of the entitlement behind the
// presented access token. Tenants are derived from the token, never from input.
func (a *App) buyerDownloadHistory(w http.ResponseWriter, r *http.Request) {
	token := bearerToken(r)
	if token == "" {
		writeError(w, http.StatusUnauthorized, "delivery_auth_required", "Open your delivery link to continue.")
		return
	}
	limit, offset, err := parseDownloadHistoryPagination(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_pagination", "Use a limit between 1 and 50 and a non-negative offset.")
		return
	}
	var entitlementID, tenantID string
	err = a.db.QueryRow(r.Context(), `SELECT e.id, e.tenant_id FROM entitlements e JOIN tenants t ON t.id=e.tenant_id AND t.status='ACTIVE' WHERE e.access_token_hash=$1 AND e.status='ACTIVE' AND e.valid_until>NOW()`, hashToken(token)).Scan(&entitlementID, &tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusUnauthorized, "delivery_auth_invalid", "The delivery session is invalid or expired.")
		return
	}
	if err != nil {
		a.logError(r, "load entitlement for download history failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The download history could not be loaded.")
		return
	}
	var total int
	if err := a.db.QueryRow(r.Context(), `SELECT COUNT(*) FROM download_events WHERE tenant_id=$1 AND entitlement_id=$2`, tenantID, entitlementID).Scan(&total); err != nil {
		a.logError(r, "count download history failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The download history could not be loaded.")
		return
	}
	rows, err := a.db.Query(r.Context(), `
		SELECT de.id, de.marker, a.file_name, COALESCE(pr.version, ''), de.result, de.created_at
		FROM download_events de
		JOIN assets a ON a.id=de.asset_id AND a.tenant_id=de.tenant_id
		LEFT JOIN product_releases pr ON pr.id=a.release_id AND pr.tenant_id=a.tenant_id
		WHERE de.tenant_id=$1 AND de.entitlement_id=$2
		ORDER BY de.created_at DESC, de.id DESC
		LIMIT $3 OFFSET $4`, tenantID, entitlementID, limit, offset)
	if err != nil {
		a.logError(r, "list download history failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The download history could not be loaded.")
		return
	}
	defer rows.Close()
	items := make([]downloadRecord, 0)
	for rows.Next() {
		var item downloadRecord
		if err := rows.Scan(&item.ID, &item.Marker, &item.FileName, &item.ReleaseVersion, &item.Result, &item.CreatedAt); err != nil {
			a.logError(r, "scan download history failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "The download history could not be loaded.")
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		a.logError(r, "iterate download history failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The download history could not be loaded.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": total})
}

// operatorDownloadEvents is the tenant-scoped trace query used by the console.
// Filters are exact matches; the tenant always comes from the operator session.
func (a *App) operatorDownloadEvents(w http.ResponseWriter, r *http.Request) {
	identity, ok := operatorIdentityFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "operator_auth_required", "Operator sign-in is required.")
		return
	}
	limit, offset, err := parsePagination(r, 50, 200)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_pagination", "Use a limit between 1 and 200 and a non-negative offset.")
		return
	}
	marker, entitlementID, err := parseDownloadTraceFilter(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_download_filter", "Use a trace code and an entitlement id of at most 64 characters.")
		return
	}
	tenantID := requestTenantID(r)
	if identity.TenantID != "" {
		tenantID = identity.TenantID
	}
	var total int
	if err := a.db.QueryRow(r.Context(), `SELECT COUNT(*) FROM download_events WHERE tenant_id=$1 AND ($2='' OR marker=$2) AND ($3='' OR entitlement_id=$3)`, tenantID, marker, entitlementID).Scan(&total); err != nil {
		a.logError(r, "count download events failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Download events could not be loaded.")
		return
	}
	rows, err := a.db.Query(r.Context(), `
		SELECT de.id, de.marker, a.file_name, COALESCE(pr.version, ''), de.result, de.created_at,
		       de.entitlement_id, de.asset_id, de.request_id
		FROM download_events de
		JOIN assets a ON a.id=de.asset_id AND a.tenant_id=de.tenant_id
		LEFT JOIN product_releases pr ON pr.id=a.release_id AND pr.tenant_id=a.tenant_id
		WHERE de.tenant_id=$1 AND ($2='' OR de.marker=$2) AND ($3='' OR de.entitlement_id=$3)
		ORDER BY de.created_at DESC, de.id DESC
		LIMIT $4 OFFSET $5`, tenantID, marker, entitlementID, limit, offset)
	if err != nil {
		a.logError(r, "list download events failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Download events could not be loaded.")
		return
	}
	defer rows.Close()
	items := make([]operatorDownloadRecord, 0)
	for rows.Next() {
		var item operatorDownloadRecord
		if err := rows.Scan(&item.ID, &item.Marker, &item.FileName, &item.ReleaseVersion, &item.Result, &item.CreatedAt, &item.EntitlementID, &item.AssetID, &item.RequestID); err != nil {
			a.logError(r, "scan download event failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "Download events could not be loaded.")
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		a.logError(r, "iterate download events failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Download events could not be loaded.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":    items,
		"total":    total,
		"limit":    limit,
		"offset":   offset,
		"has_more": offset+len(items) < total,
	})
}

// mountBuyerDownloadRoutes registers the buyer download history endpoint. It is
// public (Bearer access_token) and must be mounted inside the /api/v1 group:
//
//	a.mountBuyerDownloadRoutes(r)
func (a *App) mountBuyerDownloadRoutes(r chi.Router) {
	r.Get("/delivery/downloads", a.buyerDownloadHistory)
}

// mountOperatorDownloadRoutes registers the operator download trace query with
// the activity.read permission gate. Mount it inside the operator sub-router
// that already requires an operator session:
//
//	a.mountOperatorDownloadRoutes(r)
func (a *App) mountOperatorDownloadRoutes(r chi.Router) {
	r.With(a.requirePermission(permissionActivityRead)).Get("/downloads", a.operatorDownloadEvents)
}
