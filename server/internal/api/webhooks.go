package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
)

// Outbound webhooks (v0.9.0).
//
// Tenants register HTTPS endpoints and subscribe them to a small set of
// business events. Events are enqueued inside the same transaction as the
// business change, so a delivery row exists if and only if the change
// committed. A dispatcher claims due rows with FOR UPDATE SKIP LOCKED and
// POSTs a signed JSON body, retrying with exponential backoff before the row
// settles into DEAD. Secrets are encrypted with the same AES-GCM key
// derivation as operator MFA secrets and are only echoed once, on create or
// rotate.

const (
	webhookEndpointLimit  = 10
	webhookURLMaxLength   = 2048
	webhookNameMaxRunes   = 80
	webhookDescriptionMax = 300
	webhookMaxAttempts    = 5
	webhookHTTPTimeout    = 5 * time.Second
	webhookDeliveryPage   = 50
	webhookDeliveryMax    = 200
	webhookLastErrorMax   = 500
	webhookDispatchBatch  = 10
	// webhookStatsWindowHours is the fixed statistics window. It is a constant,
	// not a query parameter: the console renders exactly "最近 24h" and a
	// caller-chosen window would make the number incomparable between tenants.
	webhookStatsWindowHours = 24
	webhookStatsWindow      = "24 hours"
)

// webhookEvents is the closed event catalogue exposed to tenants.
var webhookEventOrder = []string{"refund.applied", "ticket.created", "ticket.replied"}

var webhookEvents = map[string]struct{}{
	"refund.applied": {},
	"ticket.created": {},
	"ticket.replied": {},
}

// webhookRetryDelays is the backoff table. A delivery failing for the fifth
// time becomes DEAD; the delays line up with attempts 1..4.
var webhookRetryDelays = []time.Duration{
	30 * time.Second,
	2 * time.Minute,
	10 * time.Minute,
	time.Hour,
	6 * time.Hour,
}

type webhookEndpoint struct {
	ID             string     `json:"id"`
	Name           string     `json:"name"`
	URL            string     `json:"url"`
	Events         []string   `json:"events"`
	Enabled        bool       `json:"enabled"`
	Description    string     `json:"description"`
	LastDeliveryAt *time.Time `json:"last_delivery_at"`
	LastStatus     string     `json:"last_status"`
	FailureCount   int        `json:"failure_count"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

type webhookEndpointInput struct {
	Name        string   `json:"name"`
	URL         string   `json:"url"`
	Events      []string `json:"events"`
	Enabled     *bool    `json:"enabled"`
	Description string   `json:"description"`
}

type webhookDelivery struct {
	ID             string          `json:"id"`
	EndpointID     string          `json:"endpoint_id"`
	EndpointName   string          `json:"endpoint_name"`
	Event          string          `json:"event"`
	Payload        json.RawMessage `json:"payload"`
	Status         string          `json:"status"`
	Attempts       int             `json:"attempts"`
	NextAttemptAt  time.Time       `json:"next_attempt_at"`
	ResponseStatus *int            `json:"response_status"`
	LastError      string          `json:"last_error"`
	DeliveredAt    *time.Time      `json:"delivered_at"`
	CreatedAt      time.Time       `json:"created_at"`
}

// webhookEndpointStat is one row of the 24h delivery digest. Counts come from a
// LEFT JOIN so an endpoint with no traffic still appears with zeroes instead of
// disappearing from the console strip.
type webhookEndpointStat struct {
	EndpointID  string  `json:"endpoint_id"`
	Name        string  `json:"name"`
	URL         string  `json:"url"`
	Enabled     bool    `json:"enabled"`
	Total       int     `json:"total"`
	Delivered   int     `json:"delivered"`
	Failed      int     `json:"failed"`
	Dead        int     `json:"dead"`
	Pending     int     `json:"pending"`
	SuccessRate float64 `json:"success_rate"`
}

// webhookBulkReplayInput is the body of POST /webhooks/deliveries/replay-bulk.
// An empty status means "both replayable states" (FAILED and DEAD); any other
// value is rejected so DELIVERED/PENDING rows can never be re-queued in bulk.
type webhookBulkReplayInput struct {
	EndpointID string `json:"endpoint_id"`
	Status     string `json:"status"`
}

func (input *webhookBulkReplayInput) normalize() {
	input.EndpointID = strings.TrimSpace(input.EndpointID)
	input.Status = strings.ToUpper(strings.TrimSpace(input.Status))
}

// statuses returns the delivery states this request may touch.
func (input webhookBulkReplayInput) statuses() ([]string, bool) {
	switch input.Status {
	case "":
		return []string{"FAILED", "DEAD"}, true
	case "FAILED":
		return []string{"FAILED"}, true
	case "DEAD":
		return []string{"DEAD"}, true
	default:
		return nil, false
	}
}

// webhookSuccessRate reports delivered/total as a percentage rounded to two
// decimals. An endpoint with no deliveries in the window reports 0, which the
// console renders as an em dash because total is zero.
func webhookSuccessRate(delivered, total int) float64 {
	if total <= 0 {
		return 0
	}
	rate := float64(delivered) / float64(total) * 100
	return math.Round(rate*100) / 100
}

func (input *webhookEndpointInput) normalize() {
	input.Name = strings.TrimSpace(input.Name)
	input.URL = strings.TrimSpace(input.URL)
	input.Description = strings.TrimSpace(input.Description)
	seen := make(map[string]struct{}, len(input.Events))
	events := make([]string, 0, len(input.Events))
	for _, event := range input.Events {
		event = strings.ToLower(strings.TrimSpace(event))
		if event == "" {
			continue
		}
		if _, ok := webhookEvents[event]; !ok {
			input.Events = nil
			return
		}
		if _, dup := seen[event]; dup {
			continue
		}
		seen[event] = struct{}{}
		events = append(events, event)
	}
	input.Events = events
}

func (input webhookEndpointInput) valid(environment string) bool {
	if input.Name == "" || len([]rune(input.Name)) > webhookNameMaxRunes {
		return false
	}
	if len(input.Description) > webhookDescriptionMax {
		return false
	}
	if len(input.URL) == 0 || len(input.URL) > webhookURLMaxLength {
		return false
	}
	if !validWebhookURL(input.URL, environment) {
		return false
	}
	return len(input.Events) > 0
}

// validWebhookURL requires HTTPS in every environment; plain HTTP is only
// tolerated for loopback development receivers.
func validWebhookURL(raw, environment string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return false
	}
	if parsed.Scheme == "https" {
		return true
	}
	if parsed.Scheme != "http" || environment == "production" {
		return false
	}
	host := parsed.Hostname()
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// validateWebhookTarget rejects endpoints that resolve to non-public addresses.
// v0.9.1 and earlier accepted any HTTPS host, which let a tenant point a
// webhook at loopback/private/link-local services (SSRF). Loopback stays allowed
// outside production so local receivers remain testable.
func validateWebhookTarget(ctx context.Context, raw, environment string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return errors.New("invalid webhook URL")
	}
	ips, err := webhookHostIPs(ctx, parsed.Hostname())
	if err != nil {
		return fmt.Errorf("resolve webhook host: %w", err)
	}
	if len(ips) == 0 {
		return errors.New("webhook host has no address")
	}
	for _, ip := range ips {
		if !webhookIPAllowed(ip, environment) {
			return fmt.Errorf("webhook target %s is not a public address", ip)
		}
	}
	return nil
}

func webhookHostIPs(ctx context.Context, host string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return net.DefaultResolver.LookupIP(lookupCtx, "ip", host)
}

// webhookIPAllowed is the single SSRF policy for save-time and dial-time checks.
func webhookIPAllowed(ip net.IP, environment string) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return environment != "production"
	}
	if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return false
	}
	if ip.IsPrivate() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		// CGNAT 100.64.0.0/10 is never a legitimate webhook target.
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return false
		}
		// RFC 2544 benchmarking space (198.18.0.0/15) is used as a fake-ip range
		// by local DNS proxies; allow it outside production so dev receivers keep
		// working, but never reach it from a production deployment.
		if environment == "production" && v4[0] == 198 && (v4[1] == 18 || v4[1] == 19) {
			return false
		}
	}
	return true
}

// webhookDialContext resolves the destination and dials only validated IPs, so
// a DNS answer cannot rebind to a private address after the save-time check.
func webhookDialContext(environment string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: webhookHTTPTimeout}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		ips, err := webhookHostIPs(ctx, host)
		if err != nil {
			return nil, err
		}
		for _, ip := range ips {
			if !webhookIPAllowed(ip, environment) {
				continue
			}
			conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if err == nil {
				return conn, nil
			}
		}
		return nil, errors.New("webhook target has no permitted address")
	}
}

func randomWebhookSecret() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func webhookPayloadBody(deliveryID, event string, createdAt time.Time, data any) ([]byte, error) {
	return json.Marshal(map[string]any{
		"id":         deliveryID,
		"event":      event,
		"created_at": createdAt.UTC().Format(time.RFC3339),
		"data":       data,
	})
}

// webhookSignature is the documented header form: sha256=<hex HMAC(secret,
// timestamp + "." + body)>.
func webhookSignature(secret []byte, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func truncateWebhookError(value string) string {
	value = strings.TrimSpace(value)
	if len([]rune(value)) <= webhookLastErrorMax {
		return value
	}
	return string([]rune(value)[:webhookLastErrorMax])
}

// enqueueWebhookEvent records one delivery per enabled endpoint subscribed to
// the event. It must run inside the caller's transaction so a rolled-back
// business change never leaves a delivery behind.
func (a *App) enqueueWebhookEvent(ctx context.Context, tx pgx.Tx, tenantID, event string, data any) error {
	rows, err := tx.Query(ctx, `SELECT id, secret_cipher FROM webhook_endpoints WHERE tenant_id=$1 AND enabled AND $2 = ANY(events)`, tenantID, event)
	if err != nil {
		return err
	}
	type endpointSecret struct{ id, cipher string }
	endpoints := make([]endpointSecret, 0, 4)
	for rows.Next() {
		var item endpointSecret
		if err := rows.Scan(&item.id, &item.cipher); err != nil {
			rows.Close()
			return err
		}
		endpoints = append(endpoints, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(endpoints) == 0 {
		return nil
	}
	for _, endpoint := range endpoints {
		deliveryID, err := randomID()
		if err != nil {
			return err
		}
		createdAt := time.Now().UTC()
		body, err := webhookPayloadBody(deliveryID, event, createdAt, data)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO webhook_deliveries (id, tenant_id, endpoint_id, event, payload, status, created_at, updated_at) VALUES ($1,$2,$3,$4,$5,'PENDING',NOW(),NOW())`, deliveryID, tenantID, endpoint.id, event, body); err != nil {
			return err
		}
	}
	return nil
}

// --- operator API -----------------------------------------------------------

func (a *App) listWebhooks(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	rows, err := a.db.Query(r.Context(), `SELECT id, name, url, events, enabled, description, last_delivery_at, COALESCE(last_status,''), failure_count, created_at, updated_at FROM webhook_endpoints WHERE tenant_id=$1 AND deleted_at IS NULL ORDER BY created_at DESC`, identity.TenantID)
	if err != nil {
		a.logError(r, "list webhook endpoints failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Webhook endpoints could not be loaded.")
		return
	}
	defer rows.Close()
	items := make([]webhookEndpoint, 0)
	for rows.Next() {
		var item webhookEndpoint
		if err := rows.Scan(&item.ID, &item.Name, &item.URL, &item.Events, &item.Enabled, &item.Description, &item.LastDeliveryAt, &item.LastStatus, &item.FailureCount, &item.CreatedAt, &item.UpdatedAt); err != nil {
			a.logError(r, "scan webhook endpoint failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "Webhook endpoints could not be loaded.")
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		a.logError(r, "iterate webhook endpoints failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Webhook endpoints could not be loaded.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items), "events": webhookEventOrder})
}

func (a *App) createWebhook(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	var input webhookEndpointInput
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "The request body is not valid JSON.")
		return
	}
	input.normalize()
	if !input.valid(a.cfg.Environment) {
		writeError(w, http.StatusBadRequest, "invalid_webhook", "Provide a name, an HTTPS URL, and at least one supported event.")
		return
	}
	if err := validateWebhookTarget(r.Context(), input.URL, a.cfg.Environment); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_webhook", "The webhook URL must resolve to a public address.")
		return
	}
	secret, err := randomWebhookSecret()
	if err != nil {
		a.logError(r, "generate webhook secret failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The webhook endpoint could not be created.")
		return
	}
	cipher, err := a.encryptMFASecret(secret)
	if err != nil {
		a.logError(r, "encrypt webhook secret failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The webhook endpoint could not be created.")
		return
	}
	enabled := true
	if input.Enabled != nil {
		enabled = *input.Enabled
	}
	id, err := randomID()
	if err != nil {
		a.logError(r, "generate webhook id failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The webhook endpoint could not be created.")
		return
	}
	tx, err := a.db.Begin(r.Context())
	if err != nil {
		a.logError(r, "begin webhook create failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The webhook endpoint could not be created.")
		return
	}
	defer tx.Rollback(r.Context())
	// Serialize the 10-endpoint quota per tenant: a plain COUNT then INSERT lets
	// two concurrent requests both pass the check.
	if _, err := tx.Exec(r.Context(), `SELECT pg_advisory_xact_lock(hashtext($1))`, identity.TenantID); err != nil {
		a.logError(r, "lock webhook quota failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The webhook endpoint could not be created.")
		return
	}
	var count int
	if err := tx.QueryRow(r.Context(), `SELECT COUNT(*) FROM webhook_endpoints WHERE tenant_id=$1 AND deleted_at IS NULL`, identity.TenantID).Scan(&count); err != nil {
		a.logError(r, "count webhook endpoints failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The webhook endpoint could not be created.")
		return
	}
	if count >= webhookEndpointLimit {
		writeError(w, http.StatusConflict, "webhook_limit_reached", "A tenant can configure at most 10 webhook endpoints.")
		return
	}
	var item webhookEndpoint
	err = tx.QueryRow(r.Context(), `INSERT INTO webhook_endpoints (id, tenant_id, name, url, secret_cipher, events, enabled, description) VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING id, name, url, events, enabled, description, last_delivery_at, COALESCE(last_status,''), failure_count, created_at, updated_at`, id, identity.TenantID, input.Name, input.URL, cipher, input.Events, enabled, input.Description).Scan(&item.ID, &item.Name, &item.URL, &item.Events, &item.Enabled, &item.Description, &item.LastDeliveryAt, &item.LastStatus, &item.FailureCount, &item.CreatedAt, &item.UpdatedAt)
	if err != nil {
		a.logError(r, "insert webhook endpoint failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The webhook endpoint could not be created.")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		a.logError(r, "commit webhook create failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The webhook endpoint could not be created.")
		return
	}
	a.recordOperatorAuditTyped(r, identity.TenantID, "WEBHOOK_CREATED", "webhook", item.ID, identity.Username)
	writeJSON(w, http.StatusCreated, map[string]any{"webhook": item, "secret": secret})
}

func (a *App) updateWebhook(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	var input webhookEndpointInput
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "The request body is not valid JSON.")
		return
	}
	input.normalize()
	if !input.valid(a.cfg.Environment) {
		writeError(w, http.StatusBadRequest, "invalid_webhook", "Provide a name, an HTTPS URL, and at least one supported event.")
		return
	}
	if err := validateWebhookTarget(r.Context(), input.URL, a.cfg.Environment); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_webhook", "The webhook URL must resolve to a public address.")
		return
	}
	enabled := true
	if input.Enabled != nil {
		enabled = *input.Enabled
	}
	var item webhookEndpoint
	err := a.db.QueryRow(r.Context(), `UPDATE webhook_endpoints SET name=$3, url=$4, events=$5, enabled=$6, description=$7, updated_at=NOW() WHERE id=$1 AND tenant_id=$2 AND deleted_at IS NULL RETURNING id, name, url, events, enabled, description, last_delivery_at, COALESCE(last_status,''), failure_count, created_at, updated_at`, chi.URLParam(r, "webhookID"), identity.TenantID, input.Name, input.URL, input.Events, enabled, input.Description).Scan(&item.ID, &item.Name, &item.URL, &item.Events, &item.Enabled, &item.Description, &item.LastDeliveryAt, &item.LastStatus, &item.FailureCount, &item.CreatedAt, &item.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "webhook_not_found", "Webhook endpoint was not found.")
		return
	}
	if err != nil {
		a.logError(r, "update webhook endpoint failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The webhook endpoint could not be updated.")
		return
	}
	a.recordOperatorAuditTyped(r, identity.TenantID, "WEBHOOK_UPDATED", "webhook", item.ID, identity.Username)
	if !item.Enabled {
		// Disabling an endpoint stops queued deliveries too: otherwise an operator
		// who disables a broken receiver would still see pending rows fire.
		_, _ = a.db.Exec(r.Context(), `UPDATE webhook_deliveries SET status='FAILED', last_error='endpoint disabled', next_attempt_at=NOW(), locked_at=NULL, locked_by=NULL, updated_at=NOW() WHERE endpoint_id=$1 AND tenant_id=$2 AND status='PENDING'`, item.ID, identity.TenantID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"webhook": item})
}

func (a *App) deleteWebhook(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	endpointID := chi.URLParam(r, "webhookID")
	// Soft delete: keep deliveries (and their audit trail) while hiding the
	// endpoint and cancelling anything still queued.
	tag, err := a.db.Exec(r.Context(), `UPDATE webhook_endpoints SET deleted_at=NOW(), enabled=false, updated_at=NOW() WHERE id=$1 AND tenant_id=$2 AND deleted_at IS NULL`, endpointID, identity.TenantID)
	if err != nil {
		a.logError(r, "delete webhook endpoint failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The webhook endpoint could not be deleted.")
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, http.StatusNotFound, "webhook_not_found", "Webhook endpoint was not found.")
		return
	}
	_, _ = a.db.Exec(r.Context(), `UPDATE webhook_deliveries SET status='FAILED', last_error='endpoint deleted', next_attempt_at=NOW(), locked_at=NULL, locked_by=NULL, updated_at=NOW() WHERE endpoint_id=$1 AND tenant_id=$2 AND status='PENDING'`, endpointID, identity.TenantID)
	a.recordOperatorAuditTyped(r, identity.TenantID, "WEBHOOK_DELETED", "webhook", endpointID, identity.Username)
	writeJSON(w, http.StatusOK, map[string]any{"status": "DELETED"})
}

func (a *App) rotateWebhookSecret(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	secret, err := randomWebhookSecret()
	if err != nil {
		a.logError(r, "generate webhook secret failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The secret could not be rotated.")
		return
	}
	cipher, err := a.encryptMFASecret(secret)
	if err != nil {
		a.logError(r, "encrypt webhook secret failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The secret could not be rotated.")
		return
	}
	tag, err := a.db.Exec(r.Context(), `UPDATE webhook_endpoints SET secret_cipher=$3, updated_at=NOW() WHERE id=$1 AND tenant_id=$2 AND deleted_at IS NULL`, chi.URLParam(r, "webhookID"), identity.TenantID, cipher)
	if err != nil {
		a.logError(r, "rotate webhook secret failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The secret could not be rotated.")
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, http.StatusNotFound, "webhook_not_found", "Webhook endpoint was not found.")
		return
	}
	// Queued deliveries would otherwise be signed with the new secret before the
	// receiver has it; park them as FAILED so the operator replays deliberately.
	_, _ = a.db.Exec(r.Context(), `UPDATE webhook_deliveries SET status='FAILED', last_error='secret rotated; replay after updating the receiver', next_attempt_at=NOW(), locked_at=NULL, locked_by=NULL, updated_at=NOW() WHERE endpoint_id=$1 AND tenant_id=$2 AND status='PENDING'`, chi.URLParam(r, "webhookID"), identity.TenantID)
	a.recordOperatorAuditTyped(r, identity.TenantID, "WEBHOOK_SECRET_ROTATED", "webhook", chi.URLParam(r, "webhookID"), identity.Username)
	writeJSON(w, http.StatusOK, map[string]any{"secret": secret})
}

func (a *App) testWebhook(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	var endpointID, rawURL, cipher string
	err := a.db.QueryRow(r.Context(), `SELECT id, url, secret_cipher FROM webhook_endpoints WHERE id=$1 AND tenant_id=$2 AND deleted_at IS NULL`, chi.URLParam(r, "webhookID"), identity.TenantID).Scan(&endpointID, &rawURL, &cipher)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "webhook_not_found", "Webhook endpoint was not found.")
		return
	}
	if err != nil {
		a.logError(r, "load webhook endpoint failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The test delivery could not be sent.")
		return
	}
	secret, err := a.decryptMFASecret(cipher)
	if err != nil {
		a.logError(r, "decrypt webhook secret failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The test delivery could not be sent.")
		return
	}
	if err := validateWebhookTarget(r.Context(), rawURL, a.cfg.Environment); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_webhook", "The webhook URL must resolve to a public address.")
		return
	}
	deliveryID, err := randomID()
	if err != nil {
		a.logError(r, "generate webhook delivery id failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The test delivery could not be sent.")
		return
	}
	body, err := webhookPayloadBody(deliveryID, "test", time.Now().UTC(), map[string]any{"message": "NOVER webhook test delivery"})
	if err != nil {
		a.logError(r, "encode webhook test payload failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The test delivery could not be sent.")
		return
	}
	statusCode, err := deliverWebhook(r.Context(), a.cfg.Environment, rawURL, secret, deliveryID, "test", body)
	lastStatus := "DELIVERED"
	if err != nil || statusCode < 200 || statusCode > 299 {
		lastStatus = "FAILED"
	}
	_, _ = a.db.Exec(r.Context(), `UPDATE webhook_endpoints SET last_delivery_at=NOW(), last_status=$3, failure_count=CASE WHEN $3='FAILED' THEN failure_count+1 ELSE 0 END WHERE id=$1 AND tenant_id=$2`, endpointID, identity.TenantID, lastStatus)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "status_code": statusCode, "error": truncateWebhookError(err.Error())})
		return
	}
	ok := statusCode >= 200 && statusCode <= 299
	response := map[string]any{"ok": ok, "status_code": statusCode}
	if !ok {
		response["error"] = fmt.Sprintf("HTTP %d", statusCode)
	}
	writeJSON(w, http.StatusOK, response)
}

func (a *App) listWebhookDeliveries(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	status := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("status")))
	if status != "" && status != "PENDING" && status != "DELIVERED" && status != "FAILED" && status != "DEAD" {
		writeError(w, http.StatusBadRequest, "invalid_webhook", "Use status PENDING, DELIVERED, FAILED, or DEAD.")
		return
	}
	limit, offset, err := parsePagination(r, webhookDeliveryPage, webhookDeliveryMax)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_pagination", "Use a limit between 1 and 200 and a non-negative offset.")
		return
	}
	endpointID := strings.TrimSpace(r.URL.Query().Get("endpoint_id"))
	var total int
	if err := a.db.QueryRow(r.Context(), `SELECT COUNT(*) FROM webhook_deliveries WHERE tenant_id=$1 AND ($2='' OR endpoint_id=$2) AND ($3='' OR status=$3)`, identity.TenantID, endpointID, status).Scan(&total); err != nil {
		a.logError(r, "count webhook deliveries failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Deliveries could not be loaded.")
		return
	}
	rows, err := a.db.Query(r.Context(), `SELECT d.id, d.endpoint_id, COALESCE(e.name,''), d.event, d.payload, d.status, d.attempts, d.next_attempt_at, d.response_status, COALESCE(d.last_error,''), d.delivered_at, d.created_at FROM webhook_deliveries d LEFT JOIN webhook_endpoints e ON e.id=d.endpoint_id AND e.tenant_id=d.tenant_id WHERE d.tenant_id=$1 AND ($2='' OR d.endpoint_id=$2) AND ($3='' OR d.status=$3) ORDER BY d.created_at DESC, d.id DESC LIMIT $4 OFFSET $5`, identity.TenantID, endpointID, status, limit, offset)
	if err != nil {
		a.logError(r, "list webhook deliveries failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Deliveries could not be loaded.")
		return
	}
	defer rows.Close()
	items := make([]webhookDelivery, 0)
	for rows.Next() {
		var item webhookDelivery
		if err := rows.Scan(&item.ID, &item.EndpointID, &item.EndpointName, &item.Event, &item.Payload, &item.Status, &item.Attempts, &item.NextAttemptAt, &item.ResponseStatus, &item.LastError, &item.DeliveredAt, &item.CreatedAt); err != nil {
			a.logError(r, "scan webhook delivery failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "Deliveries could not be loaded.")
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		a.logError(r, "iterate webhook deliveries failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Deliveries could not be loaded.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": total, "limit": limit, "offset": offset, "has_more": offset+len(items) < total})
}

// webhookDeliveryStats is the 24h digest behind the console strip. The tenant
// always comes from the operator session; there is deliberately no tenant
// parameter and no endpoint parameter, so the caller cannot widen the scope.
func (a *App) webhookDeliveryStats(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	rows, err := a.db.Query(r.Context(), `
		SELECT e.id, e.name, e.url, e.enabled,
		       COUNT(d.id),
		       COUNT(d.id) FILTER (WHERE d.status='DELIVERED'),
		       COUNT(d.id) FILTER (WHERE d.status='FAILED'),
		       COUNT(d.id) FILTER (WHERE d.status='DEAD'),
		       COUNT(d.id) FILTER (WHERE d.status='PENDING')
		FROM webhook_endpoints e
		LEFT JOIN webhook_deliveries d
		       ON d.endpoint_id=e.id
		      AND d.tenant_id=e.tenant_id
		      AND d.created_at >= NOW() - $2::interval
		WHERE e.tenant_id=$1 AND e.deleted_at IS NULL
		GROUP BY e.id, e.name, e.url, e.enabled, e.created_at
		ORDER BY e.created_at DESC`, identity.TenantID, webhookStatsWindow)
	if err != nil {
		a.logError(r, "load webhook stats failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Webhook statistics could not be loaded.")
		return
	}
	defer rows.Close()
	items := make([]webhookEndpointStat, 0)
	for rows.Next() {
		var item webhookEndpointStat
		if err := rows.Scan(&item.EndpointID, &item.Name, &item.URL, &item.Enabled, &item.Total, &item.Delivered, &item.Failed, &item.Dead, &item.Pending); err != nil {
			a.logError(r, "scan webhook stats failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "Webhook statistics could not be loaded.")
			return
		}
		item.SuccessRate = webhookSuccessRate(item.Delivered, item.Total)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		a.logError(r, "iterate webhook stats failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Webhook statistics could not be loaded.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"window_hours": webhookStatsWindowHours, "endpoints": items})
}

// replayWebhookDeliveriesBulk re-queues every replayable delivery that matches
// the filter. It mirrors the single-delivery replay state change exactly
// (PENDING, attempts reset, cleared error and locks) but only ever looks at
// FAILED/DEAD rows of enabled, non-deleted endpoints, because the dispatcher
// skips deliveries whose endpoint is disabled or deleted.
func (a *App) replayWebhookDeliveriesBulk(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	var input webhookBulkReplayInput
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "The request body is not valid JSON.")
		return
	}
	input.normalize()
	statuses, ok := input.statuses()
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_webhook", "Bulk replay only accepts status FAILED or DEAD.")
		return
	}
	if input.EndpointID != "" {
		var active bool
		err := a.db.QueryRow(r.Context(), `SELECT enabled AND deleted_at IS NULL FROM webhook_endpoints WHERE id=$1 AND tenant_id=$2`, input.EndpointID, identity.TenantID).Scan(&active)
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "webhook_not_found", "Webhook endpoint was not found.")
			return
		}
		if err != nil {
			a.logError(r, "load webhook endpoint for bulk replay failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "The deliveries could not be replayed.")
			return
		}
		if !active {
			writeError(w, http.StatusConflict, "webhook_disabled", "Enable the endpoint before replaying its deliveries.")
			return
		}
	}
	tag, err := a.db.Exec(r.Context(), `
		UPDATE webhook_deliveries d
		SET status='PENDING', attempts=0, next_attempt_at=NOW(), last_error='',
		    locked_at=NULL, locked_by=NULL, updated_at=NOW()
		FROM webhook_endpoints e
		WHERE d.endpoint_id=e.id
		  AND e.tenant_id=d.tenant_id
		  AND e.enabled
		  AND e.deleted_at IS NULL
		  AND d.tenant_id=$1
		  AND ($2='' OR d.endpoint_id=$2)
		  AND d.status = ANY($3::text[])`, identity.TenantID, input.EndpointID, statuses)
	if err != nil {
		a.logError(r, "bulk replay webhook deliveries failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The deliveries could not be replayed.")
		return
	}
	replayed := int(tag.RowsAffected())
	resourceID := input.EndpointID
	if resourceID == "" {
		resourceID = "all-endpoints"
	}
	a.recordOperatorAuditTyped(r, identity.TenantID, "WEBHOOK_DELIVERIES_REPLAYED", "webhook_deliveries", resourceID, identity.Username)
	writeJSON(w, http.StatusOK, map[string]any{"replayed": replayed})
}

func (a *App) replayWebhookDelivery(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	deliveryID := chi.URLParam(r, "deliveryID")
	var active bool
	err := a.db.QueryRow(r.Context(), `SELECT e.enabled AND e.deleted_at IS NULL FROM webhook_deliveries d JOIN webhook_endpoints e ON e.id=d.endpoint_id AND e.tenant_id=d.tenant_id WHERE d.id=$1 AND d.tenant_id=$2`, deliveryID, identity.TenantID).Scan(&active)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "webhook_not_found", "A delivery with that id was not found.")
		return
	}
	if err != nil {
		a.logError(r, "load delivery endpoint failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The delivery could not be replayed.")
		return
	}
	if !active {
		writeError(w, http.StatusConflict, "webhook_disabled", "Enable the endpoint before replaying its deliveries.")
		return
	}
	tag, err := a.db.Exec(r.Context(), `UPDATE webhook_deliveries SET status='PENDING', attempts=0, next_attempt_at=NOW(), last_error='', locked_at=NULL, locked_by=NULL, updated_at=NOW() WHERE id=$1 AND tenant_id=$2 AND status IN ('FAILED','DEAD')`, deliveryID, identity.TenantID)
	if err != nil {
		a.logError(r, "replay webhook delivery failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The delivery could not be replayed.")
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, http.StatusNotFound, "webhook_not_found", "A failed or dead delivery with that id was not found.")
		return
	}
	a.recordOperatorAuditTyped(r, identity.TenantID, "WEBHOOK_DELIVERY_REPLAYED", "webhook_delivery", deliveryID, identity.Username)
	writeJSON(w, http.StatusOK, map[string]any{"status": "PENDING"})
}

// --- dispatcher -------------------------------------------------------------

// webhookLockLease is how long a claimed delivery stays owned by one worker.
// A longer HTTP delay is bounded by webhookHTTPTimeout, so a stale lease only
// means a crashed worker left a row locked.
const webhookLockLease = "10 minutes"

// deliverWebhook performs one signed POST and returns the HTTP status code. The
// transport validates every resolved address, so rebinding DNS cannot reach a
// private network after the endpoint was saved.
func deliverWebhook(ctx context.Context, environment, rawURL, secret, deliveryID, event string, body []byte) (int, error) {
	timestamp := fmt.Sprintf("%d", time.Now().Unix())
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "NOVER-Webhooks/0.9.2")
	request.Header.Set("X-NOVER-Timestamp", timestamp)
	request.Header.Set("X-NOVER-Event", event)
	request.Header.Set("X-NOVER-Delivery", deliveryID)
	request.Header.Set("X-NOVER-Signature", webhookSignature([]byte(secret), timestamp, body))
	client := &http.Client{
		Timeout: webhookHTTPTimeout,
		Transport: &http.Transport{
			Proxy:       nil,
			DialContext: webhookDialContext(environment),
		},
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4<<10))
	return response.StatusCode, nil
}

// processWebhookBatch claims and delivers up to limit due rows. Claiming happens
// in a transaction that stamps locked_at/locked_by and skips rows another worker
// holds, so multiple API instances cannot deliver the same row twice. Rows whose
// lock is older than webhookLockLease are reclaimed (worker crash). It returns
// how many rows it attempted. Tests call this directly instead of starting the
// polling goroutine.
func (a *App) processWebhookBatch(ctx context.Context, limit int) (int, error) {
	if limit <= 0 {
		limit = webhookDispatchBatch
	}
	type pending struct {
		id, tenantID, endpointID, event string
		payload                         []byte
		attempts                        int
		url, cipher                     string
	}
	items := make([]pending, 0, limit)

	tx, err := a.db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `
		SELECT d.id, d.tenant_id, d.endpoint_id, d.event, d.payload, d.attempts, e.url, e.secret_cipher
		FROM webhook_deliveries d
		JOIN webhook_endpoints e ON e.id=d.endpoint_id AND e.tenant_id=d.tenant_id AND e.deleted_at IS NULL
		WHERE d.status='PENDING'
		  AND d.next_attempt_at<=NOW()
		  AND e.enabled
		  AND (d.locked_at IS NULL OR d.locked_at < NOW() - $2::interval)
		ORDER BY d.next_attempt_at
		LIMIT $1
		FOR UPDATE OF d SKIP LOCKED`, limit, webhookLockLease)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var item pending
		if err := rows.Scan(&item.id, &item.tenantID, &item.endpointID, &item.event, &item.payload, &item.attempts, &item.url, &item.cipher); err != nil {
			rows.Close()
			return 0, err
		}
		items = append(items, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	workerID := backgroundJobWorkerID()
	for _, item := range items {
		if _, err := tx.Exec(ctx, `UPDATE webhook_deliveries SET locked_at=NOW(), locked_by=$2, updated_at=NOW() WHERE id=$1`, item.id, workerID); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}

	for _, item := range items {
		secret, err := a.decryptMFASecret(item.cipher)
		if err != nil {
			a.recordWebhookFailure(ctx, item.id, item.tenantID, item.endpointID, item.attempts, 0, "secret decryption failed")
			continue
		}
		statusCode, deliverErr := deliverWebhook(ctx, a.cfg.Environment, item.url, secret, item.id, item.event, item.payload)
		if deliverErr == nil && statusCode >= 200 && statusCode <= 299 {
			_, _ = a.db.Exec(ctx, `UPDATE webhook_deliveries SET status='DELIVERED', attempts=attempts+1, response_status=$2, last_error='', delivered_at=NOW(), locked_at=NULL, locked_by=NULL, updated_at=NOW() WHERE id=$1`, item.id, statusCode)
			_, _ = a.db.Exec(ctx, `UPDATE webhook_endpoints SET last_delivery_at=NOW(), last_status='DELIVERED', failure_count=0 WHERE id=$1 AND tenant_id=$2`, item.endpointID, item.tenantID)
			continue
		}
		message := "non-2xx response"
		if deliverErr != nil {
			message = deliverErr.Error()
		} else {
			message = fmt.Sprintf("HTTP %d", statusCode)
		}
		a.recordWebhookFailure(ctx, item.id, item.tenantID, item.endpointID, item.attempts, statusCode, message)
	}
	return len(items), nil
}

func (a *App) recordWebhookFailure(ctx context.Context, deliveryID, tenantID, endpointID string, attempts, statusCode int, message string) {
	attempts++
	status := "PENDING"
	next := time.Now().UTC()
	if attempts >= webhookMaxAttempts {
		status = "DEAD"
		next = time.Now().UTC()
	} else {
		next = next.Add(webhookRetryDelays[attempts-1])
	}
	_, _ = a.db.Exec(ctx, `UPDATE webhook_deliveries SET status=$2, attempts=$3, next_attempt_at=$4, response_status=NULLIF($5,0), last_error=$6, locked_at=NULL, locked_by=NULL, updated_at=NOW() WHERE id=$1`, deliveryID, status, attempts, next, statusCode, truncateWebhookError(message))
	_, _ = a.db.Exec(ctx, `UPDATE webhook_endpoints SET last_delivery_at=NOW(), last_status='FAILED', failure_count=failure_count+1 WHERE id=$1 AND tenant_id=$2`, endpointID, tenantID)
}

// RunWebhookDispatcher polls due deliveries until the context is cancelled.
func (a *App) RunWebhookDispatcher(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		if _, err := a.processWebhookBatch(ctx, webhookDispatchBatch); err != nil {
			a.logger.Error("webhook dispatcher tick failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// mountOperatorWebhookRoutes registers the webhook management API. The Lead
// calls it inside the operator group in app.go.
func (a *App) mountOperatorWebhookRoutes(r chi.Router) {
	r.With(a.requirePermission(permissionWebhookRead)).Get("/webhooks", a.listWebhooks)
	// Static paths are registered before the {webhookID} patterns so chi's trie
	// always prefers them, and /webhooks/deliveries/replay-bulk never collides
	// with /webhooks/deliveries/{deliveryID}/replay.
	r.With(a.requirePermission(permissionWebhookRead)).Get("/webhooks/stats", a.webhookDeliveryStats)
	r.With(a.requirePermission(permissionWebhookRead)).Get("/webhooks/deliveries", a.listWebhookDeliveries)
	r.With(a.requirePermission(permissionWebhookManage)).Post("/webhooks/deliveries/replay-bulk", a.replayWebhookDeliveriesBulk)
	r.With(a.requirePermission(permissionWebhookManage)).Post("/webhooks", a.createWebhook)
	r.With(a.requirePermission(permissionWebhookManage)).Put("/webhooks/{webhookID}", a.updateWebhook)
	r.With(a.requirePermission(permissionWebhookManage)).Delete("/webhooks/{webhookID}", a.deleteWebhook)
	r.With(a.requirePermission(permissionWebhookManage)).Post("/webhooks/{webhookID}/rotate-secret", a.rotateWebhookSecret)
	r.With(a.requirePermission(permissionWebhookManage)).Post("/webhooks/{webhookID}/test", a.testWebhook)
	r.With(a.requirePermission(permissionWebhookManage)).Post("/webhooks/deliveries/{deliveryID}/replay", a.replayWebhookDelivery)
}
