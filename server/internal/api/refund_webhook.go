package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
)

// External refund integration (v0.6.0).
//
// An external platform (the marketplace that took the money) reports a refund
// with a signed webhook. NOVER never trusts the caller for tenant scope: the
// order reference resolves the codes, and an optional tenant_slug only narrows
// the match. Applying a refund reuses the same revocation semantics as the
// manual console refund, so delivery dies immediately either way.
const (
	refundWebhookSignatureHeader = "X-Nover-Signature"
	refundWebhookEventHeader     = "X-Nover-Event-Id"
	refundWebhookTolerance       = 300 * time.Second
	refundWebhookMaxBodyBytes    = 64 << 10
	refundWebhookRateLimit       = 60
	refundWebhookOrderRefMaxLen  = 200
	refundWebhookReasonMaxLen    = 300
	refundWebhookEventIDMaxLen   = 200
	refundWebhookSlugMaxLen      = 64
)

// refundWebhookPayload is the documented event body. Unknown fields are
// ignored on purpose: the external platform may add fields at any time and a
// signed delivery must never be dropped because of an extra key.
type refundWebhookPayload struct {
	EventID    string `json:"event_id"`
	Type       string `json:"type"`
	OrderRef   string `json:"order_ref"`
	TenantSlug string `json:"tenant_slug"`
	Reason     string `json:"reason"`
}

// refundWebhookSignature computes the documented signature:
// hex(HMAC-SHA256(secret, "<unix>" + "." + <raw body>)).
func refundWebhookSignature(secret []byte, timestamp int64, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(strconv.FormatInt(timestamp, 10)))
	_, _ = mac.Write([]byte("."))
	_, _ = mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// parseRefundWebhookSignature reads the `t=<unix>,v1=<hex>` header form.
func parseRefundWebhookSignature(header string) (int64, string, bool) {
	var rawTimestamp, rawSignature string
	for _, part := range strings.Split(header, ",") {
		key, value, found := strings.Cut(strings.TrimSpace(part), "=")
		if !found {
			return 0, "", false
		}
		switch key {
		case "t":
			rawTimestamp = value
		case "v1":
			rawSignature = value
		}
	}
	if rawTimestamp == "" || rawSignature == "" {
		return 0, "", false
	}
	timestamp, err := strconv.ParseInt(rawTimestamp, 10, 64)
	if err != nil || timestamp <= 0 {
		return 0, "", false
	}
	signature := strings.ToLower(rawSignature)
	if len(signature) != sha256.Size*2 {
		return 0, "", false
	}
	if _, err := hex.DecodeString(signature); err != nil {
		return 0, "", false
	}
	return timestamp, signature, true
}

// refundWebhookSignatureError validates the signature header and the timestamp
// window. It returns the API error code the endpoint must answer with, or an
// empty string when the delivery is authentic.
func refundWebhookSignatureError(secret []byte, header string, body []byte, now time.Time) string {
	timestamp, signature, ok := parseRefundWebhookSignature(header)
	if !ok {
		return "invalid_signature"
	}
	if delta := now.Unix() - timestamp; delta > int64(refundWebhookTolerance/time.Second) || delta < -int64(refundWebhookTolerance/time.Second) {
		return "webhook_timestamp_invalid"
	}
	provided, err := hex.DecodeString(signature)
	if err != nil {
		return "invalid_signature"
	}
	expected, _ := hex.DecodeString(refundWebhookSignature(secret, timestamp, body))
	if !hmac.Equal(provided, expected) {
		return "invalid_signature"
	}
	return ""
}

// validateRefundWebhookPayload checks the normalized body. The header event id
// is optional; when present it must agree with the body.
func validateRefundWebhookPayload(payload refundWebhookPayload, headerEventID string) string {
	if payload.EventID == "" || utf8.RuneCountInString(payload.EventID) > refundWebhookEventIDMaxLen {
		return "invalid_webhook_payload"
	}
	if headerEventID != "" && headerEventID != payload.EventID {
		return "invalid_webhook_payload"
	}
	if payload.OrderRef == "" || utf8.RuneCountInString(payload.OrderRef) > refundWebhookOrderRefMaxLen {
		return "invalid_webhook_payload"
	}
	if utf8.RuneCountInString(payload.Reason) > refundWebhookReasonMaxLen {
		return "invalid_webhook_payload"
	}
	if utf8.RuneCountInString(payload.TenantSlug) > refundWebhookSlugMaxLen {
		return "invalid_webhook_payload"
	}
	return ""
}

// mountRefundWebhookRoutes registers the public refund integration endpoint.
// The Lead calls it inside the `/api/v1` route group, so the final path is
// POST /api/v1/integrations/refunds.
func (a *App) mountRefundWebhookRoutes(r chi.Router) {
	r.Post("/integrations/refunds", a.refundWebhook)
}

func (a *App) refundWebhook(w http.ResponseWriter, r *http.Request) {
	// An unconfigured secret means the integration is explicitly switched off;
	// advertise that as 404 instead of authenticating against an empty key.
	if len(a.cfg.RefundWebhookSecret) == 0 {
		writeError(w, http.StatusNotFound, "refund_webhook_disabled", "Refund webhooks are not enabled on this deployment.")
		return
	}
	if allowed, retry := a.allowRequest(r, "refund-webhook", refundWebhookRateLimit, time.Minute); !allowed {
		setRetryAfter(w, retry)
		writeError(w, http.StatusTooManyRequests, "rate_limited", "Please wait before sending more refund webhooks.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, refundWebhookMaxBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_webhook_payload", "Send one JSON refund event smaller than 64 KiB.")
		return
	}
	// The signature covers the raw bytes, so verify before decoding: a forged
	// body must never reach the JSON parser or the database.
	if code := refundWebhookSignatureError(a.cfg.RefundWebhookSecret, r.Header.Get(refundWebhookSignatureHeader), body, time.Now()); code != "" {
		if code == "webhook_timestamp_invalid" {
			writeError(w, http.StatusUnauthorized, code, "The webhook timestamp is outside the allowed window.")
			return
		}
		writeError(w, http.StatusUnauthorized, code, "The webhook signature is invalid.")
		return
	}
	var payload refundWebhookPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_webhook_payload", "The webhook body must be a JSON refund event.")
		return
	}
	payload.EventID = strings.TrimSpace(payload.EventID)
	payload.OrderRef = cleanOrderRef(payload.OrderRef)
	payload.TenantSlug = strings.TrimSpace(payload.TenantSlug)
	payload.Reason = strings.TrimSpace(payload.Reason)
	if code := validateRefundWebhookPayload(payload, strings.TrimSpace(r.Header.Get(refundWebhookEventHeader))); code != "" {
		writeError(w, http.StatusBadRequest, code, "Send event_id, an order reference, and a reason under 300 characters.")
		return
	}
	outcome, refundedCodes, err := a.applyRefundWebhook(r.Context(), payload, body)
	if err != nil {
		a.logError(r, "apply refund webhook failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The refund could not be applied yet.")
		return
	}
	switch outcome {
	case "duplicate":
		writeJSON(w, http.StatusOK, map[string]any{"status": "duplicate"})
	case "applied":
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "applied", "refunded_codes": refundedCodes})
	default:
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "ignored", "refunded_codes": 0})
	}
}

// applyRefundWebhook records the delivery and, when the order resolves to
// refundable codes, revokes them. Every write happens in one transaction: the
// ledger row is inserted first so the unique event_id aborts a concurrent or
// replayed delivery before any code changes.
func (a *App) applyRefundWebhook(ctx context.Context, payload refundWebhookPayload, raw []byte) (string, int, error) {
	tx, err := a.db.Begin(ctx)
	if err != nil {
		return "", 0, err
	}
	defer tx.Rollback(ctx)

	tenantID := ""
	ledgerReason := payload.Reason
	if payload.TenantSlug != "" {
		err := tx.QueryRow(ctx, `SELECT id FROM tenants WHERE slug=$1 AND status='ACTIVE'`, payload.TenantSlug).Scan(&tenantID)
		if errors.Is(err, pgx.ErrNoRows) {
			// An unknown slug can never be an authorization shortcut: record the
			// delivery as ignored and leave every code untouched.
			tenantID = ""
			ledgerReason = joinReason(payload.Reason, "unknown tenant slug")
		} else if err != nil {
			return "", 0, err
		}
	}

	ledgerID, err := randomID()
	if err != nil {
		return "", 0, err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO refund_webhook_events (id, event_id, tenant_id, order_ref, status, reason, refunded_codes, payload_json) VALUES ($1,$2,NULLIF($3,''),$4,'IGNORED',$5,0,$6) ON CONFLICT (event_id) DO NOTHING`, ledgerID, payload.EventID, tenantID, payload.OrderRef, ledgerReason, json.RawMessage(raw))
	if err != nil {
		return "", 0, err
	}
	if tag.RowsAffected() == 0 {
		return "duplicate", 0, nil
	}

	type matchedCode struct {
		id            string
		tenantID      string
		entitlementID string
	}
	matched := make([]matchedCode, 0)
	if tenantID != "" || payload.TenantSlug == "" {
		rows, err := tx.Query(ctx, `
			SELECT rc.id, rc.tenant_id, COALESCE(rc.entitlement_id, '')
			FROM redeem_codes rc
			WHERE rc.external_order_ref=$1
			  AND rc.status IN ('ASSIGNED', 'REDEEMED', 'SUSPENDED')
			  AND ($2='' OR rc.tenant_id=$2)
			ORDER BY rc.created_at
			FOR UPDATE OF rc`, payload.OrderRef, tenantID)
		if err != nil {
			return "", 0, err
		}
		for rows.Next() {
			var code matchedCode
			if err := rows.Scan(&code.id, &code.tenantID, &code.entitlementID); err != nil {
				rows.Close()
				return "", 0, err
			}
			matched = append(matched, code)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return "", 0, err
		}
		rows.Close()
	}

	refundedByTenant := make(map[string]int, len(matched))
	for _, code := range matched {
		if _, err := tx.Exec(ctx, `UPDATE redeem_codes SET status='REFUNDED' WHERE id=$1 AND tenant_id=$2`, code.id, code.tenantID); err != nil {
			return "", 0, err
		}
		if err := a.markRefundProvenance(ctx, tx, code.id, code.tenantID, refundSourceWebhook, payload.Reason); err != nil {
			return "", 0, err
		}
		if code.entitlementID != "" {
			// Refund revokes delivery immediately; the delivery, ticket and
			// download endpoints all require an ACTIVE entitlement.
			if _, err := tx.Exec(ctx, `UPDATE entitlements SET status='REVOKED' WHERE id=$1 AND tenant_id=$2 AND status IN ('ACTIVE', 'SUSPENDED')`, code.entitlementID, code.tenantID); err != nil {
				return "", 0, err
			}
		}
		refundedByTenant[code.tenantID]++
	}

	status := "IGNORED"
	effectiveTenant := tenantID
	if len(matched) > 0 {
		status = "APPLIED"
		if effectiveTenant == "" {
			effectiveTenant = matched[0].tenantID
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE refund_webhook_events SET tenant_id=NULLIF($2,''), status=$3, refunded_codes=$4, processed_at=NOW() WHERE event_id=$1`, payload.EventID, effectiveTenant, status, len(matched)); err != nil {
		return "", 0, err
	}
	for codeTenant, count := range refundedByTenant {
		eventID, err := randomID()
		if err != nil {
			return "", 0, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO admin_events (id, tenant_id, actor, action, resource_type, resource_id, metadata_json) VALUES ($1,$2,'refund-webhook','REFUND_WEBHOOK_APPLIED','refund_webhook',$3,jsonb_build_object('order_ref',$4::text,'event_id',$5::text,'refunded_codes',$6::integer))`, eventID, codeTenant, ledgerID, payload.OrderRef, payload.EventID, count); err != nil {
			return "", 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return "", 0, err
	}
	if status == "APPLIED" {
		return "applied", len(matched), nil
	}
	return "ignored", 0, nil
}

// joinReason keeps a single free-form reason column readable when the webhook is
// ignored for a specific cause.
func joinReason(reason, cause string) string {
	switch {
	case reason == "":
		return cause
	case cause == "":
		return reason
	default:
		return reason + " (" + cause + ")"
	}
}
