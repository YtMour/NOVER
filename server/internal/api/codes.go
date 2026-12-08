package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
)

// bulkCodeActionLimit bounds one bulk request so a console paste cannot hold a
// transaction open for an unbounded number of code rows.
const bulkCodeActionLimit = 100

// codeActionTransition is the status change one redeem-code action produces.
// The single-code handler and the bulk handler both resolve transitions through
// planCodeAction, so the transition rules and their conflict codes stay in sync.
type codeActionTransition struct {
	allowed           bool
	errorCode         string
	message           string
	codeStatus        string
	entitlementStatus string
}

func validCodeAction(action string) bool {
	switch action {
	case "SUSPEND", "RESUME", "REVOKE", "REFUND":
		return true
	}
	return false
}

// planCodeAction mirrors the per-code state machine: SUSPENDED can be resumed,
// REVOKED/REFUNDED are terminal for suspend, and EXPIRED codes are refundable
// only while they have not been revoked or refunded yet. A rejected transition
// returns the existing contract error code so callers can keep returning 409.
func planCodeAction(action, status string, hasEntitlement bool) codeActionTransition {
	switch action {
	case "SUSPEND":
		if status == "REVOKED" || status == "REFUNDED" || status == "EXPIRED" {
			return codeActionTransition{errorCode: "code_not_changeable", message: "This code can no longer be suspended."}
		}
		return codeActionTransition{allowed: true, codeStatus: "SUSPENDED", entitlementStatus: "SUSPENDED"}
	case "RESUME":
		if status != "SUSPENDED" {
			return codeActionTransition{errorCode: "code_not_suspended", message: "Only a suspended code can be resumed."}
		}
		if !hasEntitlement {
			return codeActionTransition{allowed: true, codeStatus: "ASSIGNED"}
		}
		return codeActionTransition{allowed: true, codeStatus: "REDEEMED", entitlementStatus: "ACTIVE"}
	case "REVOKE":
		if status == "REVOKED" || status == "REFUNDED" {
			return codeActionTransition{errorCode: "code_not_changeable", message: "This code has already been revoked."}
		}
		return codeActionTransition{allowed: true, codeStatus: "REVOKED", entitlementStatus: "REVOKED"}
	case "REFUND":
		if status == "REFUNDED" {
			return codeActionTransition{errorCode: "code_not_refundable", message: "This code has already been refunded."}
		}
		if status == "REVOKED" || status == "EXPIRED" {
			return codeActionTransition{errorCode: "code_not_refundable", message: "This code can no longer be refunded."}
		}
		return codeActionTransition{allowed: true, codeStatus: "REFUNDED", entitlementStatus: "REVOKED"}
	}
	return codeActionTransition{errorCode: "invalid_action", message: "Choose suspend, resume, revoke, or refund."}
}

type bulkCodeRequest struct {
	action string
	ids    []string
	reason string
}

// parseBulkCodeRequest normalizes and validates a bulk payload. It returns the
// API error code and message instead of writing a response so the handler and
// the tests share exactly one validation path.
func parseBulkCodeRequest(codeIDs []string, action, reason string) (bulkCodeRequest, string, string) {
	action = strings.ToUpper(strings.TrimSpace(action))
	reason = strings.TrimSpace(reason)
	if !validCodeAction(action) {
		return bulkCodeRequest{}, "invalid_action", "Choose suspend, resume, revoke, or refund."
	}
	if len([]rune(reason)) > 300 {
		return bulkCodeRequest{}, "invalid_reason", "Keep the refund reason under 300 characters."
	}
	// Only refunds carry a reason, matching the single-code action contract.
	if action != "REFUND" {
		reason = ""
	}
	if len(codeIDs) == 0 || len(codeIDs) > bulkCodeActionLimit {
		return bulkCodeRequest{}, "invalid_code_ids", "Select between 1 and 100 redemption codes."
	}
	ids := make([]string, 0, len(codeIDs))
	seen := make(map[string]struct{}, len(codeIDs))
	for _, raw := range codeIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, duplicate := seen[id]; duplicate {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return bulkCodeRequest{}, "invalid_code_ids", "Select between 1 and 100 redemption codes."
	}
	return bulkCodeRequest{action: action, ids: ids, reason: reason}, "", ""
}

// codeEntitlementSnapshot carries the entitlement facts the bulk handler needs
// to decide whether a suspended code can still be resumed.
type codeEntitlementSnapshot struct {
	status     string
	validUntil time.Time
}

type bulkCodeDecision struct {
	transition codeActionTransition
	skipReason string
}

// decideBulkCodeAction applies the single-code transition rules to one code and
// adds the bulk-only rules: a no-op status change and a resume whose entitlement
// window already closed are reported as skips, so one ineligible code never
// fails the whole batch.
func decideBulkCodeAction(action, status string, entitlement *codeEntitlementSnapshot, now time.Time) bulkCodeDecision {
	transition := planCodeAction(action, status, entitlement != nil)
	if !transition.allowed {
		return bulkCodeDecision{skipReason: transition.message}
	}
	if transition.codeStatus == status {
		return bulkCodeDecision{skipReason: "This code already has that status."}
	}
	if action == "RESUME" && entitlement != nil {
		if entitlement.status != "SUSPENDED" || !entitlement.validUntil.After(now) {
			return bulkCodeDecision{skipReason: "This delivery period has ended or the entitlement is not suspended."}
		}
	}
	return bulkCodeDecision{transition: transition}
}

type bulkCodeSkip struct {
	CodeID string `json:"code_id"`
	// Code is the masked display suffix; plaintext redemption codes are only
	// stored as an HMAC, so the API cannot echo the original string back.
	Code   string `json:"code"`
	Status string `json:"code_status"`
	Reason string `json:"reason"`
}

type bulkCodeRow struct {
	status        string
	suffix        string
	entitlement   *codeEntitlementSnapshot
	entitlementID *string
}

func (a *App) createCodes(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Count            int    `json:"count"`
		CodeTTLDays      int    `json:"code_ttl_days"`
		AccessDays       int    `json:"access_days"`
		MaxDownloads     int    `json:"max_downloads"`
		ExternalOrderRef string `json:"external_order_ref"`
		ReleaseID        string `json:"release_id"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "Enter valid code batch details.")
		return
	}
	if input.Count == 0 {
		input.Count = 1
	}
	if input.CodeTTLDays == 0 {
		input.CodeTTLDays = 90
	}
	if input.AccessDays == 0 {
		input.AccessDays = 365
	}
	if input.MaxDownloads == 0 {
		input.MaxDownloads = 25
	}
	if input.Count < 1 || input.Count > 100 || input.CodeTTLDays < 1 || input.CodeTTLDays > 3650 || input.AccessDays < 1 || input.AccessDays > 3650 || input.MaxDownloads < 1 || input.MaxDownloads > 10000 || len(input.ExternalOrderRef) > 200 {
		writeError(w, http.StatusBadRequest, "invalid_code_batch", "Check code count, validity, download limit, and order reference.")
		return
	}
	productID := chi.URLParam(r, "productID")
	tx, err := a.db.Begin(r.Context())
	if err != nil {
		a.logError(r, "begin code transaction failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Codes could not be created.")
		return
	}
	defer tx.Rollback(r.Context())
	var productStatus, updatePolicy string
	var updateUntil *time.Time
	if err := tx.QueryRow(r.Context(), `SELECT status, update_policy, update_until FROM products WHERE id=$1 AND tenant_id=$2 FOR SHARE`, productID, requestTenantID(r)).Scan(&productStatus, &updatePolicy, &updateUntil); errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "product_not_found", "Product was not found.")
		return
	} else if err != nil {
		a.logError(r, "check product for codes failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Codes could not be created.")
		return
	}
	if productStatus != "ACTIVE" {
		writeError(w, http.StatusNotFound, "product_not_found", "Product was not found.")
		return
	}
	input.ReleaseID = strings.TrimSpace(input.ReleaseID)
	var releaseVersion string
	if input.ReleaseID == "" {
		err := tx.QueryRow(r.Context(), `SELECT id, version FROM product_releases WHERE product_id=$1 AND tenant_id=$2 AND status='PUBLISHED' ORDER BY published_at DESC NULLS LAST, created_at DESC LIMIT 1 FOR SHARE`, productID, requestTenantID(r)).Scan(&input.ReleaseID, &releaseVersion)
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusConflict, "published_release_required", "Publish a product release before issuing redemption codes.")
			return
		}
		if err != nil {
			a.logError(r, "load current release for codes failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "Codes could not be created.")
			return
		}
	} else if err := tx.QueryRow(r.Context(), `SELECT version FROM product_releases WHERE id=$1 AND product_id=$2 AND tenant_id=$3 AND status='PUBLISHED' FOR SHARE`, input.ReleaseID, productID, requestTenantID(r)).Scan(&releaseVersion); errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusConflict, "published_release_required", "Choose a published release for this product.")
		return
	} else if err != nil {
		a.logError(r, "check release for codes failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Codes could not be created.")
		return
	}
	issued := make([]string, 0, input.Count)
	expires := time.Now().AddDate(0, 0, input.CodeTTLDays)
	for i := 0; i < input.Count; i++ {
		code, err := newRedeemCode()
		if err != nil {
			a.logError(r, "generate redeem code failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "Codes could not be created.")
			return
		}
		id, err := randomID()
		if err != nil {
			a.logError(r, "create code id failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "Codes could not be created.")
			return
		}
		normalized := normalizeCode(code)
		_, err = tx.Exec(r.Context(), `INSERT INTO redeem_codes (id, tenant_id, product_id, release_id, code_hmac, display_suffix, external_order_ref, expires_at, access_days, max_downloads, update_policy, update_until) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`, id, requestTenantID(r), productID, input.ReleaseID, hashCode(a.cfg.RedeemHMACKey, normalized), normalized[len(normalized)-4:], cleanOrderRef(input.ExternalOrderRef), expires, input.AccessDays, input.MaxDownloads, updatePolicy, updateUntil)
		if err != nil {
			a.logError(r, "save redeem code failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "Codes could not be created.")
			return
		}
		issued = append(issued, code)
	}
	eventID, err := randomID()
	if err != nil {
		a.logError(r, "create code audit id failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Codes could not be created.")
		return
	}
	if _, err := tx.Exec(r.Context(), `INSERT INTO admin_events (id, tenant_id, actor, action, resource_type, resource_id, metadata_json) VALUES ($1,$2,$3,'CODES_ISSUED','product',$4,jsonb_build_object('count',$5::integer,'release_id',$6::text))`, eventID, requestTenantID(r), operatorActor(r), productID, input.Count, input.ReleaseID); err != nil {
		a.logError(r, "record code issuance failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Codes could not be created.")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		a.logError(r, "commit code batch failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Codes could not be created.")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"codes": issued, "code_ttl_until": expires, "access_days": input.AccessDays, "max_downloads": input.MaxDownloads, "release_id": input.ReleaseID, "release_version": releaseVersion, "update_policy": updatePolicy, "update_until": updateUntil})
}

// bulkCodeAction applies one code action to up to 100 codes of the caller's
// tenant. Codes that cannot change state are reported as skips instead of
// failing the batch, and only codes whose status actually changed are audited.
func (a *App) bulkCodeAction(w http.ResponseWriter, r *http.Request) {
	var input struct {
		CodeIDs []string `json:"code_ids"`
		Action  string   `json:"action"`
		Reason  string   `json:"reason"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "Choose a valid code action.")
		return
	}
	request, errorCode, message := parseBulkCodeRequest(input.CodeIDs, input.Action, input.Reason)
	if errorCode != "" {
		writeError(w, http.StatusBadRequest, errorCode, message)
		return
	}
	tenantID := requestTenantID(r)
	tx, err := a.db.Begin(r.Context())
	if err != nil {
		a.logError(r, "begin bulk code action failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The code action could not be completed.")
		return
	}
	defer tx.Rollback(r.Context())
	// Only the redeem_code rows of the session tenant are locked; the entitlement
	// join stays read-only so concurrent delivery reads are not blocked.
	rows, err := tx.Query(r.Context(), `
		SELECT rc.id, rc.status, rc.display_suffix, rc.entitlement_id, e.status, e.valid_until
		FROM redeem_codes rc
		LEFT JOIN entitlements e ON e.id=rc.entitlement_id AND e.tenant_id=rc.tenant_id
		WHERE rc.tenant_id=$1 AND rc.id = ANY($2)
		FOR UPDATE OF rc`, tenantID, request.ids)
	if err != nil {
		a.logError(r, "load codes for bulk action failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The code action could not be completed.")
		return
	}
	loaded := make(map[string]bulkCodeRow, len(request.ids))
	for rows.Next() {
		var id string
		var row bulkCodeRow
		var entitlementStatus *string
		var entitlementUntil *time.Time
		if err := rows.Scan(&id, &row.status, &row.suffix, &row.entitlementID, &entitlementStatus, &entitlementUntil); err != nil {
			rows.Close()
			a.logError(r, "scan codes for bulk action failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "The code action could not be completed.")
			return
		}
		if entitlementStatus != nil && entitlementUntil != nil {
			row.entitlement = &codeEntitlementSnapshot{status: *entitlementStatus, validUntil: *entitlementUntil}
		}
		loaded[id] = row
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		a.logError(r, "iterate codes for bulk action failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The code action could not be completed.")
		return
	}
	batchID, err := randomID()
	if err != nil {
		a.logError(r, "create bulk action batch id failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The code action could not be completed.")
		return
	}
	now := time.Now()
	updated := 0
	skipped := make([]bulkCodeSkip, 0)
	for _, codeID := range request.ids {
		row, ok := loaded[codeID]
		if !ok {
			// Missing and other-tenant ids are indistinguishable on purpose.
			skipped = append(skipped, bulkCodeSkip{CodeID: codeID, Reason: "The code was not found."})
			continue
		}
		decision := decideBulkCodeAction(request.action, row.status, row.entitlement, now)
		if decision.skipReason != "" {
			skipped = append(skipped, bulkCodeSkip{CodeID: codeID, Code: row.suffix, Status: row.status, Reason: decision.skipReason})
			continue
		}
		if request.action == "REFUND" {
			if err := a.markRefundProvenance(r.Context(), tx, codeID, tenantID, refundSourceManual, request.reason); err != nil {
				a.logError(r, "record bulk refund provenance failed", err)
				writeError(w, http.StatusInternalServerError, "internal_error", "The code action could not be completed.")
				return
			}
		}
		if request.action == "RESUME" && row.entitlement != nil {
			tag, err := tx.Exec(r.Context(), `UPDATE entitlements SET status='ACTIVE' WHERE id=$1 AND tenant_id=$2 AND status='SUSPENDED' AND valid_until>NOW()`, *row.entitlementID, tenantID)
			if err != nil {
				a.logError(r, "resume entitlement in bulk failed", err)
				writeError(w, http.StatusInternalServerError, "internal_error", "The code action could not be completed.")
				return
			}
			if tag.RowsAffected() != 1 {
				skipped = append(skipped, bulkCodeSkip{CodeID: codeID, Code: row.suffix, Status: row.status, Reason: "This delivery period has ended or the entitlement is not suspended."})
				continue
			}
		} else if row.entitlement != nil {
			if _, err := tx.Exec(r.Context(), `UPDATE entitlements SET status=$3 WHERE id=$1 AND tenant_id=$2 AND status IN ('ACTIVE', 'SUSPENDED')`, *row.entitlementID, tenantID, decision.transition.entitlementStatus); err != nil {
				a.logError(r, "update entitlement status in bulk failed", err)
				writeError(w, http.StatusInternalServerError, "internal_error", "The code action could not be completed.")
				return
			}
		}
		if _, err := tx.Exec(r.Context(), `UPDATE redeem_codes SET status=$3 WHERE id=$1 AND tenant_id=$2`, codeID, tenantID, decision.transition.codeStatus); err != nil {
			a.logError(r, "update code status in bulk failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "The code action could not be completed.")
			return
		}
		eventID, err := randomID()
		if err != nil {
			a.logError(r, "create bulk action audit id failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "The code action could not be completed.")
			return
		}
		if _, err := tx.Exec(r.Context(), `INSERT INTO admin_events (id, tenant_id, actor, action, resource_type, resource_id, metadata_json) VALUES ($1,$2,$3,$4,'redeem_code',$5,jsonb_build_object('status',$6::text,'previous_status',$7::text,'reason',$8::text,'bulk',true,'batch_id',$9::text))`, eventID, tenantID, operatorActor(r), request.action, codeID, decision.transition.codeStatus, row.status, request.reason, batchID); err != nil {
			a.logError(r, "record bulk code action failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "The code action could not be completed.")
			return
		}
		updated++
	}
	if err := tx.Commit(r.Context()); err != nil {
		a.logError(r, "commit bulk code action failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The code action could not be completed.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"updated": updated, "skipped": skipped})
}
