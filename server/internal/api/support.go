package api

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
)

// After-sales support (v0.6.0).
//
// Buyers reach support from the delivery page with the same access token used
// to download files; tenants and products are always derived from that token.
// Operators answer inside their tenant session and only see their own tenant's
// inbox. Every write is audited as a support_ticket resource event.

const (
	supportSubjectMaxRunes = 120
	supportMessageMaxRunes = 4000
)

type supportTicket struct {
	ID                 string    `json:"id"`
	ProductID          string    `json:"product_id"`
	ProductName        string    `json:"product_name"`
	EntitlementID      string    `json:"entitlement_id"`
	Category           string    `json:"category"`
	Subject            string    `json:"subject"`
	Status             string    `json:"status"`
	Priority           string    `json:"priority"`
	BuyerLabel         string    `json:"buyer_label"`
	MessageCount       int       `json:"message_count"`
	LastMessagePreview string    `json:"last_message_preview"`
	LastMessageAt      time.Time `json:"last_message_at"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

type supportMessage struct {
	ID          string    `json:"id"`
	AuthorKind  string    `json:"author_kind"`
	AuthorLabel string    `json:"author_label"`
	Body        string    `json:"body"`
	CreatedAt   time.Time `json:"created_at"`
}

type supportBuyerContext struct {
	EntitlementID string
	TenantID      string
	ProductID     string
}

func validSupportCategory(value string) bool {
	switch value {
	case "DOWNLOAD", "LICENSE", "REFUND", "OTHER":
		return true
	default:
		return false
	}
}

func validSupportStatus(value string) bool {
	switch value {
	case "OPEN", "PENDING", "RESOLVED", "CLOSED":
		return true
	default:
		return false
	}
}

func validSupportPriority(value string) bool {
	switch value {
	case "LOW", "NORMAL", "HIGH":
		return true
	default:
		return false
	}
}

func runeLen(value string) int {
	return len([]rune(value))
}

func supportBuyerLabel(entitlementID string) string {
	trimmed := strings.TrimSpace(entitlementID)
	if len(trimmed) >= 4 {
		return "权益 ···" + strings.ToUpper(trimmed[len(trimmed)-4:])
	}
	return "权益"
}

// loadSupportBuyer resolves the presented access token to one entitlement.
// It never accepts a caller-supplied tenant or entitlement id.
func (a *App) loadSupportBuyer(w http.ResponseWriter, r *http.Request) (supportBuyerContext, bool) {
	token := bearerToken(r)
	if token == "" {
		writeError(w, http.StatusUnauthorized, "delivery_auth_required", "Open your delivery link to continue.")
		return supportBuyerContext{}, false
	}
	var result supportBuyerContext
	err := a.db.QueryRow(r.Context(), `SELECT e.id, e.tenant_id, e.product_id FROM entitlements e JOIN tenants t ON t.id=e.tenant_id AND t.status='ACTIVE' WHERE e.access_token_hash=$1 AND e.status='ACTIVE' AND e.valid_until>NOW()`, hashToken(token)).Scan(&result.EntitlementID, &result.TenantID, &result.ProductID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusUnauthorized, "delivery_auth_invalid", "The delivery session is invalid or expired.")
		return supportBuyerContext{}, false
	}
	if err != nil {
		a.logError(r, "load entitlement for support failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Support request could not be loaded.")
		return supportBuyerContext{}, false
	}
	return result, true
}

const supportTicketFieldsSQL = `t.id, t.product_id, COALESCE(p.name, ''), t.entitlement_id, t.category, t.subject, t.status, t.priority, t.buyer_label,
	(SELECT COUNT(*)::int FROM support_ticket_messages m WHERE m.ticket_id=t.id AND m.tenant_id=t.tenant_id),
	COALESCE((SELECT left(m.body, 120) FROM support_ticket_messages m WHERE m.ticket_id=t.id AND m.tenant_id=t.tenant_id ORDER BY m.created_at DESC, m.id DESC LIMIT 1), ''),
	t.last_message_at, t.created_at, t.updated_at`

const supportTicketJoinSQL = ` FROM support_tickets t LEFT JOIN products p ON p.id=t.product_id AND p.tenant_id=t.tenant_id`

type supportScanner interface {
	Scan(dest ...any) error
}

func scanSupportTicket(row supportScanner) (supportTicket, error) {
	var ticket supportTicket
	err := row.Scan(
		&ticket.ID, &ticket.ProductID, &ticket.ProductName, &ticket.EntitlementID, &ticket.Category, &ticket.Subject,
		&ticket.Status, &ticket.Priority, &ticket.BuyerLabel, &ticket.MessageCount, &ticket.LastMessagePreview,
		&ticket.LastMessageAt, &ticket.CreatedAt, &ticket.UpdatedAt,
	)
	return ticket, err
}

func loadSupportTicketRow(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, ticketID, tenantID, entitlementID string) (supportTicket, error) {
	return scanSupportTicket(q.QueryRow(ctx, `SELECT `+supportTicketFieldsSQL+supportTicketJoinSQL+` WHERE t.id=$1 AND t.tenant_id=$2 AND ($3='' OR t.entitlement_id=$3)`, ticketID, tenantID, entitlementID))
}

func (a *App) querySupportTickets(ctx context.Context, tenantID, statusFilter, entitlementID string, limit, offset int) ([]supportTicket, error) {
	rows, err := a.db.Query(ctx, `SELECT `+supportTicketFieldsSQL+supportTicketJoinSQL+` WHERE t.tenant_id=$1 AND ($2='' OR t.entitlement_id=$2) AND ($3='' OR t.status=$3) ORDER BY t.last_message_at DESC, t.id DESC LIMIT $4 OFFSET $5`, tenantID, entitlementID, statusFilter, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]supportTicket, 0)
	for rows.Next() {
		ticket, err := scanSupportTicket(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, ticket)
	}
	return items, rows.Err()
}

func (a *App) loadSupportMessages(ctx context.Context, tenantID, ticketID string) ([]supportMessage, error) {
	rows, err := a.db.Query(ctx, `SELECT id, author_kind, author_label, body, created_at FROM support_ticket_messages WHERE tenant_id=$1 AND ticket_id=$2 ORDER BY created_at, id`, tenantID, ticketID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]supportMessage, 0)
	for rows.Next() {
		var item supportMessage
		if err := rows.Scan(&item.ID, &item.AuthorKind, &item.AuthorLabel, &item.Body, &item.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func insertSupportMessage(ctx context.Context, tx pgx.Tx, tenantID, ticketID, authorKind, authorLabel, body string) (supportMessage, error) {
	messageID, err := randomID()
	if err != nil {
		return supportMessage{}, err
	}
	var created time.Time
	err = tx.QueryRow(ctx, `INSERT INTO support_ticket_messages (id, tenant_id, ticket_id, author_kind, author_label, body) VALUES ($1,$2,$3,$4,$5,$6) RETURNING created_at`, messageID, tenantID, ticketID, authorKind, authorLabel, body).Scan(&created)
	if err != nil {
		return supportMessage{}, err
	}
	return supportMessage{ID: messageID, AuthorKind: authorKind, AuthorLabel: authorLabel, Body: body, CreatedAt: created}, nil
}

func insertSupportAudit(ctx context.Context, tx pgx.Tx, tenantID, actor, action, ticketID, status, category string) error {
	eventID, err := randomID()
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO admin_events (id, tenant_id, actor, action, resource_type, resource_id, metadata_json) VALUES ($1,$2,$3,$4,'support_ticket',$5,jsonb_build_object('status',$6::text,'category',$7::text))`, eventID, tenantID, actor, action, ticketID, status, category)
	return err
}

// --- buyer endpoints -------------------------------------------------------

func (a *App) createSupportTicket(w http.ResponseWriter, r *http.Request) {
	buyer, ok := a.loadSupportBuyer(w, r)
	if !ok {
		return
	}
	if allowed, retry := a.limit.allow("support_create:"+hex.EncodeToString(hashToken(bearerToken(r))), 5, time.Hour); !allowed {
		setRetryAfter(w, retry)
		writeError(w, http.StatusTooManyRequests, "rate_limited", "Too many support requests. Please wait and try again.")
		return
	}
	var input struct {
		Category string `json:"category"`
		Subject  string `json:"subject"`
		Message  string `json:"message"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_ticket_input", "Choose a category, a subject, and a message.")
		return
	}
	input.Category = strings.ToUpper(strings.TrimSpace(input.Category))
	input.Subject = strings.TrimSpace(input.Subject)
	input.Message = strings.TrimSpace(input.Message)
	if !validSupportCategory(input.Category) || runeLen(input.Subject) < 1 || runeLen(input.Subject) > supportSubjectMaxRunes || runeLen(input.Message) < 1 || runeLen(input.Message) > supportMessageMaxRunes {
		writeError(w, http.StatusBadRequest, "invalid_ticket_input", "Choose a category, a subject within 120 characters, and a message within 4000 characters.")
		return
	}
	ticketID, err := randomID()
	if err != nil {
		a.logError(r, "create support ticket id failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The support request could not be created.")
		return
	}
	tx, err := a.db.Begin(r.Context())
	if err != nil {
		a.logError(r, "begin support ticket transaction failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The support request could not be created.")
		return
	}
	defer tx.Rollback(r.Context())
	buyerLabel := supportBuyerLabel(buyer.EntitlementID)
	if _, err := tx.Exec(r.Context(), `INSERT INTO support_tickets (id, tenant_id, entitlement_id, product_id, category, subject, status, priority, buyer_label, requester) VALUES ($1,$2,$3,$4,$5,$6,'OPEN','NORMAL',$7,'buyer')`, ticketID, buyer.TenantID, buyer.EntitlementID, buyer.ProductID, input.Category, input.Subject, buyerLabel); err != nil {
		a.logError(r, "create support ticket failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The support request could not be created.")
		return
	}
	if _, err := insertSupportMessage(r.Context(), tx, buyer.TenantID, ticketID, "BUYER", "买家", input.Message); err != nil {
		a.logError(r, "create first support message failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The support request could not be created.")
		return
	}
	if err := insertSupportAudit(r.Context(), tx, buyer.TenantID, "buyer", "TICKET_CREATED", ticketID, "OPEN", input.Category); err != nil {
		a.logError(r, "audit support ticket creation failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The support request could not be created.")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		a.logError(r, "commit support ticket failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The support request could not be created.")
		return
	}
	ticket, err := loadSupportTicketRow(r.Context(), a.db, ticketID, buyer.TenantID, buyer.EntitlementID)
	if err != nil {
		a.logError(r, "load created support ticket failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The support request could not be created.")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"ticket": ticket})
}

func (a *App) listBuyerSupportTickets(w http.ResponseWriter, r *http.Request) {
	buyer, ok := a.loadSupportBuyer(w, r)
	if !ok {
		return
	}
	items, err := a.querySupportTickets(r.Context(), buyer.TenantID, "", buyer.EntitlementID, 20, 0)
	if err != nil {
		a.logError(r, "list buyer support tickets failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Support tickets could not be loaded.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *App) buyerSupportTicket(w http.ResponseWriter, r *http.Request) {
	buyer, ok := a.loadSupportBuyer(w, r)
	if !ok {
		return
	}
	ticket, err := loadSupportTicketRow(r.Context(), a.db, chi.URLParam(r, "ticketID"), buyer.TenantID, buyer.EntitlementID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "ticket_not_found", "This support ticket was not found.")
		return
	}
	if err != nil {
		a.logError(r, "load buyer support ticket failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The support ticket could not be loaded.")
		return
	}
	messages, err := a.loadSupportMessages(r.Context(), buyer.TenantID, ticket.ID)
	if err != nil {
		a.logError(r, "load buyer support messages failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The support ticket could not be loaded.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ticket": ticket, "messages": messages})
}

func (a *App) replyBuyerSupportTicket(w http.ResponseWriter, r *http.Request) {
	buyer, ok := a.loadSupportBuyer(w, r)
	if !ok {
		return
	}
	if allowed, retry := a.limit.allow("support_reply:"+hex.EncodeToString(hashToken(bearerToken(r))), 20, time.Hour); !allowed {
		setRetryAfter(w, retry)
		writeError(w, http.StatusTooManyRequests, "rate_limited", "Too many support replies. Please wait and try again.")
		return
	}
	var input struct {
		Message string `json:"message"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_ticket_input", "Write a reply within 4000 characters.")
		return
	}
	input.Message = strings.TrimSpace(input.Message)
	if runeLen(input.Message) < 1 || runeLen(input.Message) > supportMessageMaxRunes {
		writeError(w, http.StatusBadRequest, "invalid_ticket_input", "Write a reply within 4000 characters.")
		return
	}
	ticketID := chi.URLParam(r, "ticketID")
	tx, err := a.db.Begin(r.Context())
	if err != nil {
		a.logError(r, "begin buyer support reply failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The reply could not be saved.")
		return
	}
	defer tx.Rollback(r.Context())
	var status, category string
	err = tx.QueryRow(r.Context(), `SELECT status, category FROM support_tickets WHERE id=$1 AND tenant_id=$2 AND entitlement_id=$3 FOR UPDATE`, ticketID, buyer.TenantID, buyer.EntitlementID).Scan(&status, &category)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "ticket_not_found", "This support ticket was not found.")
		return
	}
	if err != nil {
		a.logError(r, "lock buyer support ticket failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The reply could not be saved.")
		return
	}
	if status == "CLOSED" {
		writeError(w, http.StatusConflict, "ticket_closed", "This support ticket is closed. Start a new ticket to continue.")
		return
	}
	nextStatus := status
	if status == "RESOLVED" {
		nextStatus = "OPEN"
	}
	message, err := insertSupportMessage(r.Context(), tx, buyer.TenantID, ticketID, "BUYER", "买家", input.Message)
	if err != nil {
		a.logError(r, "create buyer support reply failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The reply could not be saved.")
		return
	}
	if _, err := tx.Exec(r.Context(), `UPDATE support_tickets SET status=$3, last_message_at=NOW(), updated_at=NOW() WHERE id=$1 AND tenant_id=$2`, ticketID, buyer.TenantID, nextStatus); err != nil {
		a.logError(r, "touch buyer support ticket failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The reply could not be saved.")
		return
	}
	if err := insertSupportAudit(r.Context(), tx, buyer.TenantID, "buyer", "TICKET_REPLIED", ticketID, nextStatus, category); err != nil {
		a.logError(r, "audit buyer support reply failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The reply could not be saved.")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		a.logError(r, "commit buyer support reply failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The reply could not be saved.")
		return
	}
	ticket, err := loadSupportTicketRow(r.Context(), a.db, ticketID, buyer.TenantID, buyer.EntitlementID)
	if err != nil {
		a.logError(r, "load buyer support ticket after reply failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The reply could not be saved.")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"message": message, "ticket": ticket})
}

// --- operator endpoints ----------------------------------------------------

func (a *App) listOperatorSupportTickets(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	limit, offset, err := parsePagination(r, 20, 100)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_pagination", "Use a limit between 1 and 100 and a non-negative offset.")
		return
	}
	statusFilter := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("status")))
	if statusFilter != "" && !validSupportStatus(statusFilter) {
		writeError(w, http.StatusBadRequest, "invalid_ticket_status", "Filter by OPEN, PENDING, RESOLVED, or CLOSED.")
		return
	}
	counts := map[string]int{"OPEN": 0, "PENDING": 0, "RESOLVED": 0, "CLOSED": 0}
	rows, err := a.db.Query(r.Context(), `SELECT status, COUNT(*)::int FROM support_tickets WHERE tenant_id=$1 GROUP BY status`, identity.TenantID)
	if err != nil {
		a.logError(r, "load support ticket counts failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Support tickets could not be loaded.")
		return
	}
	for rows.Next() {
		var status string
		var count int
		if err := rows.Scan(&status, &count); err != nil {
			rows.Close()
			a.logError(r, "scan support ticket count failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "Support tickets could not be loaded.")
			return
		}
		counts[status] = count
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		a.logError(r, "iterate support ticket counts failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Support tickets could not be loaded.")
		return
	}

	var total int
	if err := a.db.QueryRow(r.Context(), `SELECT COUNT(*) FROM support_tickets t WHERE t.tenant_id=$1 AND ($2='' OR t.status=$2)`, identity.TenantID, statusFilter).Scan(&total); err != nil {
		a.logError(r, "count support tickets failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Support tickets could not be loaded.")
		return
	}
	items, err := a.querySupportTickets(r.Context(), identity.TenantID, statusFilter, "", limit, offset)
	if err != nil {
		a.logError(r, "list support tickets failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Support tickets could not be loaded.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": total, "limit": limit, "offset": offset, "has_more": offset+len(items) < total, "counts": counts})
}

func (a *App) operatorSupportTicket(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	ticket, err := loadSupportTicketRow(r.Context(), a.db, chi.URLParam(r, "ticketID"), identity.TenantID, "")
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "ticket_not_found", "This support ticket was not found.")
		return
	}
	if err != nil {
		a.logError(r, "load operator support ticket failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The support ticket could not be loaded.")
		return
	}
	messages, err := a.loadSupportMessages(r.Context(), identity.TenantID, ticket.ID)
	if err != nil {
		a.logError(r, "load operator support messages failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The support ticket could not be loaded.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ticket": ticket, "messages": messages})
}

func (a *App) replyOperatorSupportTicket(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	var input struct {
		Message string `json:"message"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_ticket_input", "Write a reply within 4000 characters.")
		return
	}
	input.Message = strings.TrimSpace(input.Message)
	if runeLen(input.Message) < 1 || runeLen(input.Message) > supportMessageMaxRunes {
		writeError(w, http.StatusBadRequest, "invalid_ticket_input", "Write a reply within 4000 characters.")
		return
	}
	ticketID := chi.URLParam(r, "ticketID")
	tx, err := a.db.Begin(r.Context())
	if err != nil {
		a.logError(r, "begin operator support reply failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The reply could not be saved.")
		return
	}
	defer tx.Rollback(r.Context())
	var status, category string
	err = tx.QueryRow(r.Context(), `SELECT status, category FROM support_tickets WHERE id=$1 AND tenant_id=$2 FOR UPDATE`, ticketID, identity.TenantID).Scan(&status, &category)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "ticket_not_found", "This support ticket was not found.")
		return
	}
	if err != nil {
		a.logError(r, "lock operator support ticket failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The reply could not be saved.")
		return
	}
	author := identity.DisplayName
	if strings.TrimSpace(author) == "" {
		author = identity.Username
	}
	message, err := insertSupportMessage(r.Context(), tx, identity.TenantID, ticketID, "OPERATOR", author, input.Message)
	if err != nil {
		a.logError(r, "create operator support reply failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The reply could not be saved.")
		return
	}
	nextStatus := status
	if status == "OPEN" {
		nextStatus = "PENDING"
	}
	if _, err := tx.Exec(r.Context(), `UPDATE support_tickets SET status=$3, last_message_at=NOW(), updated_at=NOW() WHERE id=$1 AND tenant_id=$2`, ticketID, identity.TenantID, nextStatus); err != nil {
		a.logError(r, "touch operator support ticket failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The reply could not be saved.")
		return
	}
	if err := insertSupportAudit(r.Context(), tx, identity.TenantID, identity.Username, "TICKET_REPLIED", ticketID, nextStatus, category); err != nil {
		a.logError(r, "audit operator support reply failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The reply could not be saved.")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		a.logError(r, "commit operator support reply failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The reply could not be saved.")
		return
	}
	ticket, err := loadSupportTicketRow(r.Context(), a.db, ticketID, identity.TenantID, "")
	if err != nil {
		a.logError(r, "load operator support ticket after reply failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The reply could not be saved.")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"message": message, "ticket": ticket})
}

func (a *App) updateOperatorSupportTicket(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	var input struct {
		Status   *string `json:"status"`
		Priority *string `json:"priority"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_ticket_input", "Choose a status or priority to update.")
		return
	}
	var nextStatus, nextPriority string
	if input.Status != nil {
		nextStatus = strings.ToUpper(strings.TrimSpace(*input.Status))
		if !validSupportStatus(nextStatus) {
			writeError(w, http.StatusBadRequest, "invalid_ticket_status", "Choose OPEN, PENDING, RESOLVED, or CLOSED.")
			return
		}
	}
	if input.Priority != nil {
		nextPriority = strings.ToUpper(strings.TrimSpace(*input.Priority))
		if !validSupportPriority(nextPriority) {
			writeError(w, http.StatusBadRequest, "invalid_ticket_priority", "Choose LOW, NORMAL, or HIGH.")
			return
		}
	}
	if nextStatus == "" && nextPriority == "" {
		writeError(w, http.StatusBadRequest, "invalid_ticket_input", "Choose a status or priority to update.")
		return
	}
	ticketID := chi.URLParam(r, "ticketID")
	tx, err := a.db.Begin(r.Context())
	if err != nil {
		a.logError(r, "begin support ticket update failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The support ticket could not be updated.")
		return
	}
	defer tx.Rollback(r.Context())
	var status, category, priority string
	err = tx.QueryRow(r.Context(), `SELECT status, category, priority FROM support_tickets WHERE id=$1 AND tenant_id=$2 FOR UPDATE`, ticketID, identity.TenantID).Scan(&status, &category, &priority)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "ticket_not_found", "This support ticket was not found.")
		return
	}
	if err != nil {
		a.logError(r, "lock support ticket for update failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The support ticket could not be updated.")
		return
	}
	if nextStatus == "" {
		nextStatus = status
	}
	if nextPriority == "" {
		nextPriority = priority
	}
	if _, err := tx.Exec(r.Context(), `UPDATE support_tickets SET status=$3, priority=$4, updated_at=NOW() WHERE id=$1 AND tenant_id=$2`, ticketID, identity.TenantID, nextStatus, nextPriority); err != nil {
		a.logError(r, "update support ticket failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The support ticket could not be updated.")
		return
	}
	eventID, err := randomID()
	if err != nil {
		a.logError(r, "create support ticket audit id failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The support ticket could not be updated.")
		return
	}
	if _, err := tx.Exec(r.Context(), `INSERT INTO admin_events (id, tenant_id, actor, action, resource_type, resource_id, metadata_json) VALUES ($1,$2,$3,'TICKET_STATUS_CHANGED','support_ticket',$4,jsonb_build_object('status',$5::text,'previous_status',$6::text,'priority',$7::text,'previous_priority',$8::text,'category',$9::text))`, eventID, identity.TenantID, identity.Username, ticketID, nextStatus, status, nextPriority, priority, category); err != nil {
		a.logError(r, "audit support ticket status change failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The support ticket could not be updated.")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		a.logError(r, "commit support ticket update failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The support ticket could not be updated.")
		return
	}
	ticket, err := loadSupportTicketRow(r.Context(), a.db, ticketID, identity.TenantID, "")
	if err != nil {
		a.logError(r, "load support ticket after update failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The support ticket could not be updated.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ticket": ticket})
}

// --- route mounts ----------------------------------------------------------

// mountBuyerSupportRoutes registers the buyer-facing ticket endpoints. It must
// be mounted inside the public /api/v1 group; the handlers authenticate with
// the delivery access token.
func (a *App) mountBuyerSupportRoutes(r chi.Router) {
	r.Post("/support/tickets", a.createSupportTicket)
	r.Get("/support/tickets", a.listBuyerSupportTickets)
	r.Get("/support/tickets/{ticketID}", a.buyerSupportTicket)
	r.Post("/support/tickets/{ticketID}/messages", a.replyBuyerSupportTicket)
}

// mountOperatorSupportRoutes registers the tenant support inbox. It must be
// mounted inside the operator sub-router that already requires a session.
func (a *App) mountOperatorSupportRoutes(r chi.Router) {
	r.With(a.requirePermission(permissionSupportRead)).Get("/support/tickets", a.listOperatorSupportTickets)
	r.With(a.requirePermission(permissionSupportRead)).Get("/support/tickets/{ticketID}", a.operatorSupportTicket)
	r.With(a.requirePermission(permissionSupportManage)).Post("/support/tickets/{ticketID}/messages", a.replyOperatorSupportTicket)
	r.With(a.requirePermission(permissionSupportManage)).Patch("/support/tickets/{ticketID}", a.updateOperatorSupportTicket)
}
