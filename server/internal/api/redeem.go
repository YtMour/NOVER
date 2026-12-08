package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// entitlementAssetVisibilitySQL decides which assets an entitlement may see.
// It requires the aliases a (asset), e (entitlement), ar (asset release) and
// base (entitlement base release). The base release and legacy unversioned
// files are always visible; newer releases additionally respect the update
// policy snapshot taken when the redemption code was issued.
const entitlementAssetVisibilitySQL = `(
	a.release_id IS NULL
	OR a.release_id = e.release_id
	OR (
		ar.status = 'PUBLISHED'
		AND (e.release_id IS NULL OR ar.published_at >= base.published_at)
		AND CASE COALESCE(e.update_policy, 'LIFETIME')
			WHEN 'LIFETIME' THEN TRUE
			WHEN 'TILL_DATE' THEN (e.update_until IS NOT NULL AND ar.published_at <= e.update_until)
			WHEN 'CURRENT_ONLY' THEN FALSE
			ELSE TRUE
		END
	)
)`

// redeemCodeHash validates a presented code and returns its HMAC. Redemption
// and the status lookup share this one normalization path, so both accept
// exactly the same spellings of a code and neither can drift from the other.
func redeemCodeHash(secret []byte, code string) ([]byte, bool) {
	if !validRedeemCode(code) {
		return nil, false
	}
	return hashCode(secret, code), true
}

// rotateAccessToken issues a fresh delivery token for an entitlement and
// returns it together with the hash that must be stored for it.
//
// The derivation stays in the newAccessToken family (HMAC over the entitlement
// ID and the code HMAC) but mixes in a random nonce, so every issuance is a
// different ticket. Callers write the returned hash over
// entitlements.access_token_hash, which is what makes rotation meaningful: any
// link handed out earlier stops authenticating the moment the new hash lands.
func rotateAccessToken(accessKey []byte, entitlementID string, codeHash []byte) (string, []byte, error) {
	nonce, err := newOpaqueToken()
	if err != nil {
		return "", nil, err
	}
	mac := hmac.New(sha256.New, accessKey)
	_, _ = mac.Write([]byte("entitlement:" + entitlementID + ":" + base64.RawURLEncoding.EncodeToString(codeHash) + ":" + nonce))
	token := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return token, hashToken(token), nil
}

func (a *App) redeem(w http.ResponseWriter, r *http.Request) {
	if allowed, retry := a.allowRequest(r, "redeem", 12, time.Minute); !allowed {
		setRetryAfter(w, retry)
		writeError(w, http.StatusTooManyRequests, "rate_limited", "Too many attempts. Please wait and try again.")
		return
	}
	var input struct {
		Code string `json:"code"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "Enter a valid redemption code.")
		return
	}
	codeHash, ok := redeemCodeHash(a.cfg.RedeemHMACKey, input.Code)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_code_format", "Check the code and try again.")
		return
	}
	tx, err := a.db.Begin(r.Context())
	if err != nil {
		a.logError(r, "begin redemption transaction failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The code could not be checked.")
		return
	}
	defer tx.Rollback(r.Context())
	var codeID, productID, releaseID, status, tenantID, updatePolicy string
	var updateUntil *time.Time
	var expiresAt time.Time
	var accessDays, maxDownloads int
	// code_hmac is globally unique: the presented credential identifies its
	// tenant without trusting a client-supplied tenant ID.
	err = tx.QueryRow(r.Context(), `SELECT c.id, c.tenant_id, c.product_id, COALESCE(c.release_id, ''), c.status, c.expires_at, c.access_days, c.max_downloads, COALESCE(c.update_policy, ''), c.update_until FROM redeem_codes c JOIN tenants t ON t.id=c.tenant_id AND t.status='ACTIVE' WHERE c.code_hmac=$1 FOR UPDATE OF c`, codeHash).Scan(&codeID, &tenantID, &productID, &releaseID, &status, &expiresAt, &accessDays, &maxDownloads, &updatePolicy, &updateUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "code_not_found", "This code was not recognized. Check it and try again.")
		return
	}
	if err != nil {
		a.logError(r, "lookup redemption code failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The code could not be checked.")
		return
	}
	if status == "REDEEMED" {
		var entitlementID string
		err := tx.QueryRow(r.Context(), `SELECT id FROM entitlements WHERE redeem_code_id=$1 AND tenant_id=$2`, codeID, tenantID).Scan(&entitlementID)
		if err != nil {
			a.logError(r, "load existing entitlement failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "The delivery session could not be restored.")
			return
		}
		// Re-entering an already redeemed code re-issues the ticket: the new
		// token replaces the stored hash, so a link that was lost or leaked
		// stops working. This must stay identical to the lookup endpoint, or a
		// rotation there would strand the token this branch hands out.
		accessToken, tokenHash, err := rotateAccessToken(a.cfg.AccessTokenKey, entitlementID, codeHash)
		if err != nil {
			a.logError(r, "rotate access token failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "The delivery session could not be restored.")
			return
		}
		if _, err := tx.Exec(r.Context(), `UPDATE entitlements SET access_token_hash=$1 WHERE id=$2 AND tenant_id=$3`, tokenHash, entitlementID, tenantID); err != nil {
			a.logError(r, "update access token hash failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "The delivery session could not be restored.")
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			a.logError(r, "commit repeated redemption failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "The delivery session could not be restored.")
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"access_token": accessToken, "product_id": productID})
		return
	}
	if status != "ASSIGNED" {
		writeError(w, http.StatusGone, "code_unavailable", "This code is no longer available.")
		return
	}
	if !expiresAt.After(time.Now()) {
		_, _ = tx.Exec(r.Context(), `UPDATE redeem_codes SET status='EXPIRED' WHERE id=$1 AND tenant_id=$2`, codeID, tenantID)
		if err := tx.Commit(r.Context()); err != nil {
			a.logError(r, "mark code expired failed", err)
		}
		writeError(w, http.StatusGone, "code_expired", "This code has expired.")
		return
	}
	entitlementID, err := randomID()
	if err != nil {
		a.logError(r, "create entitlement id failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The code could not be redeemed.")
		return
	}
	accessToken := newAccessToken(a.cfg.AccessTokenKey, entitlementID, codeHash)
	validUntil := time.Now().AddDate(0, 0, accessDays)
	_, err = tx.Exec(r.Context(), `INSERT INTO entitlements (id, tenant_id, redeem_code_id, product_id, release_id, update_policy, update_until, access_token_hash, valid_until, max_downloads) VALUES ($1,$2,$3,$4,NULLIF($5,''),NULLIF($6,''),$7,$8,$9,$10)`, entitlementID, tenantID, codeID, productID, releaseID, updatePolicy, updateUntil, hashToken(accessToken), validUntil, maxDownloads)
	if err == nil {
		_, err = tx.Exec(r.Context(), `UPDATE redeem_codes SET status='REDEEMED', redeemed_at=NOW(), entitlement_id=$3 WHERE id=$1 AND tenant_id=$2`, codeID, tenantID, entitlementID)
	}
	if err != nil {
		a.logError(r, "create entitlement failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The code could not be redeemed.")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		a.logError(r, "commit redemption failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The code could not be redeemed.")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"access_token": accessToken, "product_id": productID})
}

// redeemLookupEntitlement is the entitlement state a lookup needs, kept as a
// plain value so the status mapping stays a pure function.
type redeemLookupEntitlement struct {
	Found   bool
	Status  string
	Expired bool
}

// redeemLookupState is the buyer-visible classification of one redemption code.
type redeemLookupState struct {
	Status     string
	IssueToken bool
	Hint       string
}

// classifyRedeemLookup maps the stored code and entitlement state onto the
// statuses the buyer may see. The mapping is total and defensive: anything the
// API does not recognize resolves to a terminal status without a token, so a
// data anomaly can never hand out delivery access.
//
// expires_at on the code only bounds the redemption window. Once a code is
// REDEEMED its entitlement's valid_until governs, so an expired code whose
// entitlement is still active stays ACTIVE.
func classifyRedeemLookup(codeStatus string, codeExpired bool, ent redeemLookupEntitlement) redeemLookupState {
	switch codeStatus {
	case "SUSPENDED":
		return redeemLookupState{Status: "SUSPENDED", Hint: "code_suspended"}
	case "REVOKED":
		return redeemLookupState{Status: "REVOKED", Hint: "code_revoked"}
	case "REFUNDED":
		return redeemLookupState{Status: "REFUNDED", Hint: "code_refunded"}
	case "EXPIRED":
		return redeemLookupState{Status: "EXPIRED", Hint: "code_expired"}
	case "ASSIGNED":
		if codeExpired {
			return redeemLookupState{Status: "EXPIRED", Hint: "code_expired"}
		}
		return redeemLookupState{Status: "ASSIGNED"}
	case "REDEEMED":
		// Falls through to the entitlement state below.
	default:
		return redeemLookupState{Status: "REVOKED", Hint: "code_unknown"}
	}
	if !ent.Found {
		return redeemLookupState{Status: "REVOKED", Hint: "entitlement_missing"}
	}
	switch ent.Status {
	case "ACTIVE":
		if ent.Expired {
			return redeemLookupState{Status: "EXPIRED", Hint: "entitlement_expired"}
		}
		return redeemLookupState{Status: "ACTIVE", IssueToken: true}
	case "SUSPENDED":
		return redeemLookupState{Status: "SUSPENDED", Hint: "entitlement_suspended"}
	case "REVOKED":
		return redeemLookupState{Status: "REVOKED", Hint: "entitlement_revoked"}
	case "EXPIRED":
		return redeemLookupState{Status: "EXPIRED", Hint: "entitlement_expired"}
	default:
		return redeemLookupState{Status: "REVOKED", Hint: "entitlement_unknown"}
	}
}

// redeemLookupResponse is the public projection of one redemption code. It
// deliberately carries no order reference, tenant, code ID or entitlement ID:
// the code itself is the only credential the caller holds.
type redeemLookupResponse struct {
	Status        string     `json:"status"`
	ProductName   string     `json:"product_name"`
	CodeTTLUntil  *time.Time `json:"code_ttl_until,omitempty"`
	AccessDays    int        `json:"access_days,omitempty"`
	MaxDownloads  int        `json:"max_downloads,omitempty"`
	AccessToken   string     `json:"access_token,omitempty"`
	ValidUntil    *time.Time `json:"valid_until,omitempty"`
	DownloadsUsed *int       `json:"downloads_used,omitempty"`
	Hint          string     `json:"hint,omitempty"`
}

// redeemLookup answers "where is my link?" for a buyer who lost the delivery
// URL. For an ACTIVE entitlement it re-issues the ticket, which means the
// previously handed out link stops working: that is the point of a recovery
// flow, and it is stated in the response docs and on the web page.
func (a *App) redeemLookup(w http.ResponseWriter, r *http.Request) {
	// Same per-IP bucket style as redemption, with a wider budget because a
	// buyer checking status may retry more often than someone redeeming once.
	if allowed, retry := a.allowRequest(r, "redeem_lookup", 30, time.Minute); !allowed {
		setRetryAfter(w, retry)
		writeError(w, http.StatusTooManyRequests, "rate_limited", "Too many lookups. Please wait and try again.")
		return
	}
	var input struct {
		Code string `json:"code"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "Enter a valid redemption code.")
		return
	}
	codeHash, ok := redeemCodeHash(a.cfg.RedeemHMACKey, input.Code)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_code_format", "Check the code and try again.")
		return
	}

	tx, err := a.db.Begin(r.Context())
	if err != nil {
		a.logError(r, "begin redemption lookup transaction failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The code could not be checked.")
		return
	}
	defer tx.Rollback(r.Context())

	var codeID, tenantID, codeStatus, productName string
	var expiresAt time.Time
	var accessDays, codeMaxDownloads int
	// code_hmac is globally unique, so the presented credential identifies its
	// tenant; a suspended tenant behaves exactly as it does on redemption.
	err = tx.QueryRow(r.Context(), `SELECT c.id, c.tenant_id, c.status, c.expires_at, c.access_days, c.max_downloads, p.name FROM redeem_codes c JOIN tenants t ON t.id=c.tenant_id AND t.status='ACTIVE' JOIN products p ON p.id=c.product_id AND p.tenant_id=c.tenant_id WHERE c.code_hmac=$1`, codeHash).Scan(&codeID, &tenantID, &codeStatus, &expiresAt, &accessDays, &codeMaxDownloads, &productName)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "code_not_found", "This code was not recognized. Check it and try again.")
		return
	}
	if err != nil {
		a.logError(r, "lookup redemption code failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The code could not be checked.")
		return
	}

	// FOR UPDATE serializes concurrent lookups of the same code, so two tabs
	// cannot rotate the token against each other and leave the buyer holding a
	// hash that is no longer stored.
	ent := redeemLookupEntitlement{}
	var entitlementID string
	var validUntil time.Time
	var entitlementMaxDownloads, downloadsUsed int
	err = tx.QueryRow(r.Context(), `SELECT id, status, valid_until, max_downloads, downloads_issued FROM entitlements WHERE redeem_code_id=$1 AND tenant_id=$2 FOR UPDATE`, codeID, tenantID).Scan(&entitlementID, &ent.Status, &validUntil, &entitlementMaxDownloads, &downloadsUsed)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		ent.Found = false
	case err != nil:
		a.logError(r, "lookup entitlement failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The code could not be checked.")
		return
	default:
		ent.Found = true
		ent.Expired = !validUntil.After(time.Now())
	}

	state := classifyRedeemLookup(codeStatus, !expiresAt.After(time.Now()), ent)
	response := redeemLookupResponse{Status: state.Status, ProductName: productName, Hint: state.Hint}
	switch {
	case state.Status == "ASSIGNED":
		ttl := expiresAt
		response.CodeTTLUntil = &ttl
		response.AccessDays = accessDays
		response.MaxDownloads = codeMaxDownloads
	case state.IssueToken:
		accessToken, tokenHash, err := rotateAccessToken(a.cfg.AccessTokenKey, entitlementID, codeHash)
		if err != nil {
			a.logError(r, "rotate access token failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "The code could not be checked.")
			return
		}
		if _, err := tx.Exec(r.Context(), `UPDATE entitlements SET access_token_hash=$1 WHERE id=$2 AND tenant_id=$3`, tokenHash, entitlementID, tenantID); err != nil {
			a.logError(r, "update access token hash failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "The code could not be checked.")
			return
		}
		used := downloadsUsed
		until := validUntil
		response.AccessToken = accessToken
		response.ValidUntil = &until
		response.MaxDownloads = entitlementMaxDownloads
		response.DownloadsUsed = &used
	}
	if err := tx.Commit(r.Context()); err != nil {
		a.logError(r, "commit redemption lookup failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The code could not be checked.")
		return
	}
	writeJSON(w, http.StatusOK, response)
}

// deliveryUpdate is one published release that the entitlement's update policy
// makes available on top of its base release.
type deliveryUpdate struct {
	ReleaseID   string    `json:"release_id"`
	Version     string    `json:"version"`
	Changelog   string    `json:"changelog"`
	PublishedAt time.Time `json:"published_at"`
}

func (a *App) delivery(w http.ResponseWriter, r *http.Request) {
	token := bearerToken(r)
	if token == "" {
		writeError(w, http.StatusUnauthorized, "delivery_auth_required", "Open your delivery link to continue.")
		return
	}
	var result struct {
		EntitlementID string           `json:"entitlement_id"`
		ValidUntil    time.Time        `json:"valid_until"`
		MaxDownloads  int              `json:"max_downloads"`
		DownloadsUsed int              `json:"downloads_used"`
		BaseReleaseID string           `json:"base_release_id,omitempty"`
		BaseVersion   string           `json:"base_version,omitempty"`
		UpdatePolicy  string           `json:"update_policy"`
		UpdateUntil   *time.Time       `json:"update_until"`
		Product       product          `json:"product"`
		Assets        []asset          `json:"assets"`
		Updates       []deliveryUpdate `json:"updates"`
	}
	result.Assets = make([]asset, 0)
	result.Updates = make([]deliveryUpdate, 0)
	var tenantID string
	var images []byte
	err := a.db.QueryRow(r.Context(), `SELECT e.id, e.tenant_id, e.valid_until, e.max_downloads, e.downloads_issued, COALESCE(e.release_id, ''), COALESCE(base.version, ''), COALESCE(e.update_policy, 'LIFETIME'), e.update_until, `+
		`p.id, p.tenant_id, ''::text, ''::text, ''::text, `+productListFieldsSQL+
		` FROM entitlements e JOIN tenants t ON t.id=e.tenant_id AND t.status='ACTIVE' JOIN products p ON p.id=e.product_id AND p.tenant_id=e.tenant_id LEFT JOIN product_releases base ON base.id=e.release_id AND base.tenant_id=e.tenant_id WHERE e.access_token_hash=$1 AND e.status='ACTIVE' AND e.valid_until>NOW()`, hashToken(token)).Scan(
		&result.EntitlementID, &tenantID, &result.ValidUntil, &result.MaxDownloads, &result.DownloadsUsed, &result.BaseReleaseID, &result.BaseVersion, &result.UpdatePolicy, &result.UpdateUntil,
		&result.Product.ID, &result.Product.TenantID, &result.Product.TenantName, &result.Product.OwnerUserID, &result.Product.OwnerName,
		&result.Product.Name, &result.Product.Description, &result.Product.Detail, &result.Product.Highlights,
		&result.Product.LicenseTerms, &result.Product.Requirements, &result.Product.SupportPeriod,
		&result.Product.UpdatePolicy, &result.Product.UpdateUntil, &result.Product.Status,
		&result.Product.CurrentReleaseVersion, &result.Product.CurrentReleaseChangelog, &result.Product.AssetCount, &images)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusUnauthorized, "delivery_auth_invalid", "The delivery session is invalid or expired.")
		return
	}
	if err != nil {
		a.logError(r, "load delivery failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The delivery could not be loaded.")
		return
	}
	if result.Product.Highlights == nil {
		result.Product.Highlights = []string{}
	}
	if len(images) > 0 {
		if err := json.Unmarshal(images, &result.Product.Images); err != nil {
			a.logError(r, "decode delivery product images failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "The delivery could not be loaded.")
			return
		}
	}
	if result.UpdatePolicy == "" {
		result.UpdatePolicy = "LIFETIME"
	}

	rows, err := a.db.Query(r.Context(), `
		SELECT a.id, a.product_id, COALESCE(a.release_id, ''), COALESCE(ar.version, ''), a.file_name, a.mime_type, a.size_bytes, a.sha256
		FROM assets a
		JOIN entitlements e ON e.id=$1 AND e.tenant_id=$2
		LEFT JOIN product_releases ar ON ar.id=a.release_id AND ar.tenant_id=a.tenant_id
		LEFT JOIN product_releases base ON base.id=e.release_id AND base.tenant_id=e.tenant_id
		WHERE a.product_id=e.product_id AND a.tenant_id=e.tenant_id
		  AND `+entitlementAssetVisibilitySQL+`
		ORDER BY ar.published_at DESC NULLS LAST, a.created_at DESC`, result.EntitlementID, tenantID)
	if err != nil {
		a.logError(r, "load delivery assets failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The delivery could not be loaded.")
		return
	}
	defer rows.Close()
	for rows.Next() {
		var item asset
		if err := rows.Scan(&item.ID, &item.ProductID, &item.ReleaseID, &item.ReleaseVersion, &item.FileName, &item.MIMEType, &item.SizeBytes, &item.SHA256); err != nil {
			a.logError(r, "scan delivery asset failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "The delivery could not be loaded.")
			return
		}
		result.Assets = append(result.Assets, item)
	}
	if err := rows.Err(); err != nil {
		a.logError(r, "iterate delivery assets failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The delivery could not be loaded.")
		return
	}

	// Newer published releases the entitlement's update policy still covers.
	// The base release itself is excluded, and the visibility CASE mirrors
	// entitlementAssetVisibilitySQL so the update list can never advertise a
	// version the buyer cannot download.
	updateRows, err := a.db.Query(r.Context(), `
		SELECT pr.id, pr.version, pr.changelog, pr.published_at
		FROM entitlements e
		JOIN product_releases pr ON pr.tenant_id=e.tenant_id AND pr.product_id=e.product_id
		LEFT JOIN product_releases base ON base.id=e.release_id AND base.tenant_id=e.tenant_id
		WHERE e.id=$1 AND e.tenant_id=$2
		  AND pr.status='PUBLISHED'
		  AND pr.published_at IS NOT NULL
		  AND (e.release_id IS NULL OR pr.id <> e.release_id)
		  AND (e.release_id IS NULL OR pr.published_at >= base.published_at)
		  AND CASE COALESCE(e.update_policy, 'LIFETIME')
			WHEN 'LIFETIME' THEN TRUE
			WHEN 'TILL_DATE' THEN (e.update_until IS NOT NULL AND pr.published_at <= e.update_until)
			WHEN 'CURRENT_ONLY' THEN FALSE
			ELSE TRUE
		  END
		ORDER BY pr.published_at DESC, pr.id DESC`, result.EntitlementID, tenantID)
	if err != nil {
		a.logError(r, "load delivery updates failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The delivery could not be loaded.")
		return
	}
	defer updateRows.Close()
	for updateRows.Next() {
		var item deliveryUpdate
		if err := updateRows.Scan(&item.ReleaseID, &item.Version, &item.Changelog, &item.PublishedAt); err != nil {
			a.logError(r, "scan delivery update failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "The delivery could not be loaded.")
			return
		}
		result.Updates = append(result.Updates, item)
	}
	if err := updateRows.Err(); err != nil {
		a.logError(r, "iterate delivery updates failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The delivery could not be loaded.")
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func cleanOrderRef(value string) string {
	return strings.TrimSpace(value)
}
