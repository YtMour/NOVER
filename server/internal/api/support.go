package api

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
)

// After-sales support (v0.6.0, attachments + SLA in v0.7.0).
//
// Buyers reach support from the delivery page with the same access token used
// to download files; tenants and products are always derived from that token.
// Operators answer inside their tenant session and only see their own tenant's
// inbox. Every write is audited as a support_ticket resource event.
//
// SLA windows are fixed in this release: 24h for the first operator response
// and 72h for resolution. Attachments are stored in the private STORAGE_DIR
// volume; the database keeps display metadata and the generated storage key.

const (
	supportSubjectMaxRunes = 120
	supportMessageMaxRunes = 4000

	supportAttachmentMaxBytes     = 10 << 20
	supportAttachmentMaxPerTicket = 10
	supportAttachmentNameMaxRunes = 180

	supportFirstResponseWindow = "24 hours"
	supportResolveWindow       = "72 hours"
)

var supportAttachmentContentTypes = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".pdf":  "application/pdf",
	".txt":  "text/plain",
	".zip":  "application/zip",
}

type supportAttachment struct {
	ID          string    `json:"id"`
	TicketID    string    `json:"ticket_id"`
	MessageID   string    `json:"message_id,omitempty"`
	FileName    string    `json:"file_name"`
	ContentType string    `json:"content_type"`
	SizeBytes   int64     `json:"size_bytes"`
	AuthorKind  string    `json:"author_kind"`
	CreatedAt   time.Time `json:"created_at"`
}

type supportTicket struct {
	ID                 string     `json:"id"`
	ProductID          string     `json:"product_id"`
	ProductName        string     `json:"product_name"`
	EntitlementID      string     `json:"entitlement_id"`
	Category           string     `json:"category"`
	Subject            string     `json:"subject"`
	Status             string     `json:"status"`
	Priority           string     `json:"priority"`
	BuyerLabel         string     `json:"buyer_label"`
	MessageCount       int        `json:"message_count"`
	LastMessagePreview string     `json:"last_message_preview"`
	LastMessageAt      time.Time  `json:"last_message_at"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
	FirstResponseDue   time.Time  `json:"first_response_due"`
	ResolveDue         time.Time  `json:"resolve_due"`
	FirstRespondedAt   *time.Time `json:"first_responded_at"`
}

type supportMessage struct {
	ID          string              `json:"id"`
	AuthorKind  string              `json:"author_kind"`
	AuthorLabel string              `json:"author_label"`
	Body        string              `json:"body"`
	CreatedAt   time.Time           `json:"created_at"`
	Attachments []supportAttachment `json:"attachments"`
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

// cleanSupportAttachmentName keeps only the base name of a client-supplied
// file name and drops control characters. The storage path never uses this
// value; it is display metadata that later becomes Content-Disposition.
func cleanSupportAttachmentName(raw string) (string, bool) {
	name := strings.ReplaceAll(raw, "\\", "/")
	if index := strings.LastIndex(name, "/"); index >= 0 {
		name = name[index+1:]
	}
	var builder strings.Builder
	for _, char := range name {
		if char < 0x20 || char == 0x7f {
			continue
		}
		builder.WriteRune(char)
	}
	cleaned := strings.TrimSpace(builder.String())
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return "", false
	}
	runes := []rune(cleaned)
	if len(runes) > supportAttachmentNameMaxRunes {
		runes = runes[:supportAttachmentNameMaxRunes]
	}
	return string(runes), true
}

// supportAttachmentContentType maps an allowed extension to the canonical
// media type. The declared client Content-Type is deliberately ignored so a
// renamed executable cannot claim image/png.
func supportAttachmentContentType(fileName string) (string, bool) {
	contentType, ok := supportAttachmentContentTypes[strings.ToLower(filepath.Ext(fileName))]
	return contentType, ok
}

func supportAttachmentLimitReached(existing int) bool {
	return existing >= supportAttachmentMaxPerTicket
}

// supportAttachmentDisposition renders an RFC 6266 attachment header. The
// quoted filename keeps an ASCII-safe fallback for older clients while the RFC
// 5987 filename* parameter carries the original UTF-8 name, so Chinese file
// names survive the download.
func supportAttachmentDisposition(fileName string) string {
	return `attachment; filename="` + asciiAttachmentFallback(fileName) + `"; filename*=UTF-8''` + encodeRFC5987(fileName)
}

func asciiAttachmentFallback(fileName string) string {
	var builder strings.Builder
	for _, char := range fileName {
		if char >= 0x20 && char <= 0x7e && char != '"' && char != '\\' {
			builder.WriteRune(char)
			continue
		}
		builder.WriteByte('_')
	}
	fallback := strings.TrimSpace(builder.String())
	if fallback == "" {
		return "attachment"
	}
	return fallback
}

func isRFC5987AttrChar(char byte) bool {
	switch {
	case char >= 'a' && char <= 'z', char >= 'A' && char <= 'Z', char >= '0' && char <= '9':
		return true
	}
	switch char {
	case '!', '#', '$', '&', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	}
	return false
}

func encodeRFC5987(value string) string {
	var builder strings.Builder
	for index := 0; index < len(value); index++ {
		char := value[index]
		if isRFC5987AttrChar(char) {
			builder.WriteByte(char)
			continue
		}
		builder.WriteByte('%')
		builder.WriteString(strings.ToUpper(hex.EncodeToString([]byte{char})))
	}
	return builder.String()
}

// supportAttachmentStorageKey keeps attachment blobs under the tenant/ticket
// prefix. Only generated ids enter the path; the original file name does not.
func supportAttachmentStorageKey(tenantID, ticketID, attachmentID string) (string, error) {
	for _, segment := range []string{tenantID, ticketID, attachmentID} {
		if !storageSegmentPattern.MatchString(segment) {
			return "", errors.New("invalid support attachment storage segment")
		}
	}
	return filepath.ToSlash(filepath.Join("tenants", tenantID, "support", ticketID, attachmentID)), nil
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
	t.last_message_at, t.created_at, t.updated_at, t.first_response_due, t.resolve_due, t.first_responded_at`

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
		&ticket.FirstResponseDue, &ticket.ResolveDue, &ticket.FirstRespondedAt,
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
		item.Attachments = []supportAttachment{}
		items = append(items, item)
	}
	return items, rows.Err()
}

const supportAttachmentFieldsSQL = `a.id, a.ticket_id, COALESCE(a.message_id, ''), a.file_name, a.content_type, a.size_bytes, a.author_kind, a.created_at`

func scanSupportAttachment(row supportScanner) (supportAttachment, error) {
	var item supportAttachment
	err := row.Scan(&item.ID, &item.TicketID, &item.MessageID, &item.FileName, &item.ContentType, &item.SizeBytes, &item.AuthorKind, &item.CreatedAt)
	return item, err
}

// loadSupportAttachments returns every attachment of one ticket. Uploads are
// currently not bound to a message, so the top-level list is authoritative and
// messages[].attachments stays empty until an upload carries a message id.
func (a *App) loadSupportAttachments(ctx context.Context, tenantID, ticketID string) ([]supportAttachment, error) {
	rows, err := a.db.Query(ctx, `SELECT `+supportAttachmentFieldsSQL+` FROM support_ticket_attachments a WHERE a.tenant_id=$1 AND a.ticket_id=$2 ORDER BY a.created_at, a.id`, tenantID, ticketID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]supportAttachment, 0)
	for rows.Next() {
		item, err := scanSupportAttachment(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func groupSupportAttachments(messages []supportMessage, attachments []supportAttachment) {
	byMessage := make(map[string][]supportAttachment, len(attachments))
	for _, item := range attachments {
		if item.MessageID == "" {
			continue
		}
		byMessage[item.MessageID] = append(byMessage[item.MessageID], item)
	}
	for index := range messages {
		list := byMessage[messages[index].ID]
		if list == nil {
			list = []supportAttachment{}
		}
		messages[index].Attachments = list
	}
}

func (a *App) loadSupportThread(ctx context.Context, tenantID, ticketID string) ([]supportMessage, []supportAttachment, error) {
	messages, err := a.loadSupportMessages(ctx, tenantID, ticketID)
	if err != nil {
		return nil, nil, err
	}
	attachments, err := a.loadSupportAttachments(ctx, tenantID, ticketID)
	if err != nil {
		return nil, nil, err
	}
	groupSupportAttachments(messages, attachments)
	return messages, attachments, nil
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
	return supportMessage{ID: messageID, AuthorKind: authorKind, AuthorLabel: authorLabel, Body: body, CreatedAt: created, Attachments: []supportAttachment{}}, nil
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
	if _, err := tx.Exec(r.Context(), `INSERT INTO support_tickets (id, tenant_id, entitlement_id, product_id, category, subject, status, priority, buyer_label, requester, first_response_due, resolve_due) VALUES ($1,$2,$3,$4,$5,$6,'OPEN','NORMAL',$7,'buyer', NOW() + $8::interval, NOW() + $9::interval)`, ticketID, buyer.TenantID, buyer.EntitlementID, buyer.ProductID, input.Category, input.Subject, buyerLabel, supportFirstResponseWindow, supportResolveWindow); err != nil {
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
	if err := a.enqueueWebhookEvent(r.Context(), tx, buyer.TenantID, "ticket.created", map[string]any{
		"ticket_id": ticketID,
		"status":    "OPEN",
		"category":  input.Category,
		"subject":   input.Subject,
	}); err != nil {
		a.logError(r, "enqueue ticket.created webhook failed", err)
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
	messages, attachments, err := a.loadSupportThread(r.Context(), buyer.TenantID, ticket.ID)
	if err != nil {
		a.logError(r, "load buyer support messages failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The support ticket could not be loaded.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ticket": ticket, "messages": messages, "attachments": attachments})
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
	if err := a.enqueueWebhookEvent(r.Context(), tx, buyer.TenantID, "ticket.replied", map[string]any{
		"ticket_id":   ticketID,
		"status":      nextStatus,
		"category":    category,
		"author_kind": "buyer",
	}); err != nil {
		a.logError(r, "enqueue ticket.replied webhook failed", err)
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
	messages, attachments, err := a.loadSupportThread(r.Context(), identity.TenantID, ticket.ID)
	if err != nil {
		a.logError(r, "load operator support messages failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The support ticket could not be loaded.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ticket": ticket, "messages": messages, "attachments": attachments})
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
	if _, err := tx.Exec(r.Context(), `UPDATE support_tickets SET status=$3, first_responded_at=COALESCE(first_responded_at, NOW()), last_message_at=NOW(), updated_at=NOW() WHERE id=$1 AND tenant_id=$2`, ticketID, identity.TenantID, nextStatus); err != nil {
		a.logError(r, "touch operator support ticket failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The reply could not be saved.")
		return
	}
	if err := insertSupportAudit(r.Context(), tx, identity.TenantID, identity.Username, "TICKET_REPLIED", ticketID, nextStatus, category); err != nil {
		a.logError(r, "audit operator support reply failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The reply could not be saved.")
		return
	}
	if err := a.enqueueWebhookEvent(r.Context(), tx, identity.TenantID, "ticket.replied", map[string]any{
		"ticket_id":   ticketID,
		"status":      nextStatus,
		"category":    category,
		"author_kind": "operator",
	}); err != nil {
		a.logError(r, "enqueue operator ticket.replied webhook failed", err)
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

// --- attachments -----------------------------------------------------------

// uploadBuyerSupportAttachment stores one screenshot/log for a ticket that was
// opened with the presented delivery token. Rate limited per credential.
func (a *App) uploadBuyerSupportAttachment(w http.ResponseWriter, r *http.Request) {
	buyer, ok := a.loadSupportBuyer(w, r)
	if !ok {
		return
	}
	if allowed, retry := a.limit.allow("support_attachment:"+hex.EncodeToString(hashToken(bearerToken(r))), 10, time.Hour); !allowed {
		setRetryAfter(w, retry)
		writeError(w, http.StatusTooManyRequests, "rate_limited", "Too many attachment uploads. Please wait and try again.")
		return
	}
	a.storeSupportAttachment(w, r, buyer.TenantID, buyer.EntitlementID, "BUYER", "buyer")
}

// uploadOperatorSupportAttachment stores one reply attachment inside the
// operator session tenant. Rate limited per session (30/hour).
func (a *App) uploadOperatorSupportAttachment(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	if allowed, retry := a.limit.allow("support_attachment_operator:"+hex.EncodeToString(hashToken(bearerToken(r))), 30, time.Hour); !allowed {
		setRetryAfter(w, retry)
		writeError(w, http.StatusTooManyRequests, "rate_limited", "Too many attachment uploads. Please wait and try again.")
		return
	}
	author := identity.Username
	a.storeSupportAttachment(w, r, identity.TenantID, "", "OPERATOR", author)
}

// storeSupportAttachment validates and persists exactly one multipart file.
// A non-empty entitlementID additionally scopes the ticket to the buyer's
// entitlement; the operator path passes "" and relies on the tenant session.
func (a *App) storeSupportAttachment(w http.ResponseWriter, r *http.Request, tenantID, entitlementID, authorKind, actor string) {
	r.Body = http.MaxBytesReader(w, r.Body, supportAttachmentMaxBytes+(1<<20))
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "attachment_too_large", "Attachments must be smaller than 10 MB.")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_attachment", "Attach exactly one file.")
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	if len(r.MultipartForm.File["file"]) != 1 {
		writeError(w, http.StatusBadRequest, "invalid_attachment", "Attach exactly one file.")
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_attachment", "Attach exactly one file.")
		return
	}
	defer file.Close()
	fileName, ok := cleanSupportAttachmentName(header.Filename)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_attachment", "The attachment file name is invalid.")
		return
	}
	contentType, ok := supportAttachmentContentType(fileName)
	if !ok {
		writeError(w, http.StatusUnsupportedMediaType, "attachment_type_unsupported", "Attach a PNG, JPEG, PDF, TXT, or ZIP file.")
		return
	}
	data, err := io.ReadAll(io.LimitReader(file, supportAttachmentMaxBytes+1))
	if err != nil {
		a.logError(r, "read support attachment failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The attachment could not be uploaded.")
		return
	}
	if len(data) == 0 {
		writeError(w, http.StatusBadRequest, "invalid_attachment", "The attachment is empty.")
		return
	}
	if len(data) > supportAttachmentMaxBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "attachment_too_large", "Attachments must be smaller than 10 MB.")
		return
	}
	// Content validation runs before any database work: the extension whitelist
	// was applied above, the magic number and (for ZIP) the central directory
	// are checked on the buffered payload. ZIP entries are never decompressed.
	kind, err := inspectUploadKind(fileName, uploadHead(data))
	if err != nil {
		if !writeUploadGuardError(w, err) {
			a.logError(r, "inspect support attachment failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "The attachment could not be uploaded.")
		}
		return
	}
	if kind == uploadKindZIP {
		if err := validateZipReader(bytes.NewReader(data), int64(len(data))); err != nil {
			if !writeUploadGuardError(w, err) {
				a.logError(r, "validate support attachment archive failed", err)
				writeError(w, http.StatusInternalServerError, "internal_error", "The attachment could not be uploaded.")
			}
			return
		}
	}

	ticketID := chi.URLParam(r, "ticketID")
	tx, err := a.db.Begin(r.Context())
	if err != nil {
		a.logError(r, "begin support attachment upload failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The attachment could not be uploaded.")
		return
	}
	defer tx.Rollback(r.Context())
	var status string
	if entitlementID != "" {
		err = tx.QueryRow(r.Context(), `SELECT status FROM support_tickets WHERE id=$1 AND tenant_id=$2 AND entitlement_id=$3 FOR UPDATE`, ticketID, tenantID, entitlementID).Scan(&status)
	} else {
		err = tx.QueryRow(r.Context(), `SELECT status FROM support_tickets WHERE id=$1 AND tenant_id=$2 FOR UPDATE`, ticketID, tenantID).Scan(&status)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "ticket_not_found", "This support ticket was not found.")
		return
	}
	if err != nil {
		a.logError(r, "lock support ticket for attachment failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The attachment could not be uploaded.")
		return
	}
	if status == "CLOSED" {
		writeError(w, http.StatusConflict, "ticket_closed", "This support ticket is closed. Start a new ticket to continue.")
		return
	}
	var existing int
	if err := tx.QueryRow(r.Context(), `SELECT COUNT(*)::int FROM support_ticket_attachments WHERE tenant_id=$1 AND ticket_id=$2`, tenantID, ticketID).Scan(&existing); err != nil {
		a.logError(r, "count support attachments failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The attachment could not be uploaded.")
		return
	}
	if supportAttachmentLimitReached(existing) {
		writeError(w, http.StatusConflict, "attachment_limit_reached", "A ticket can hold at most 10 attachments.")
		return
	}
	attachmentID, err := randomID()
	if err != nil {
		a.logError(r, "create support attachment id failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The attachment could not be uploaded.")
		return
	}
	key, err := supportAttachmentStorageKey(tenantID, ticketID, attachmentID)
	if err != nil {
		a.logError(r, "create support attachment storage key failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The attachment could not be uploaded.")
		return
	}
	destination, validPath := safeStoragePath(a.cfg.StorageDir, key)
	if !validPath {
		a.logError(r, "invalid support attachment storage path", errors.New("storage key outside storage dir"))
		writeError(w, http.StatusInternalServerError, "internal_error", "The attachment could not be uploaded.")
		return
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o750); err != nil {
		a.logError(r, "create support attachment directory failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The attachment could not be uploaded.")
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(destination), ".attachment-*")
	if err != nil {
		a.logError(r, "create support attachment temporary file failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The attachment could not be uploaded.")
		return
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		a.logError(r, "write support attachment failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The attachment could not be uploaded.")
		return
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		a.logError(r, "sync support attachment failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The attachment could not be uploaded.")
		return
	}
	if err := tmp.Close(); err != nil {
		a.logError(r, "close support attachment failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The attachment could not be uploaded.")
		return
	}
	if err := os.Rename(tmpPath, destination); err != nil {
		a.logError(r, "finalize support attachment failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The attachment could not be uploaded.")
		return
	}
	item := supportAttachment{ID: attachmentID, TicketID: ticketID, FileName: fileName, ContentType: contentType, SizeBytes: int64(len(data)), AuthorKind: authorKind}
	if err = tx.QueryRow(r.Context(), `INSERT INTO support_ticket_attachments (id, tenant_id, ticket_id, author_kind, file_name, content_type, size_bytes, storage_key) VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING created_at`, item.ID, tenantID, ticketID, item.AuthorKind, item.FileName, item.ContentType, item.SizeBytes, key).Scan(&item.CreatedAt); err == nil {
		var eventID string
		eventID, err = randomID()
		if err == nil {
			_, err = tx.Exec(r.Context(), `INSERT INTO admin_events (id, tenant_id, actor, action, resource_type, resource_id, metadata_json) VALUES ($1,$2,$3,'ATTACHMENT_UPLOADED','support_ticket',$4,jsonb_build_object('attachment_id',$5::text,'file_name',$6::text,'content_type',$7::text,'size_bytes',$8::bigint,'author_kind',$9::text))`, eventID, tenantID, actor, ticketID, item.ID, item.FileName, item.ContentType, item.SizeBytes, item.AuthorKind)
		}
	}
	if err == nil {
		err = tx.Commit(r.Context())
	}
	if err != nil {
		_ = os.Remove(destination)
		a.logError(r, "save support attachment metadata failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The attachment could not be uploaded.")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"attachment": item})
}

// downloadBuyerSupportAttachment streams one attachment after checking the
// attachment -> ticket -> entitlement chain for the presented delivery token.
func (a *App) downloadBuyerSupportAttachment(w http.ResponseWriter, r *http.Request) {
	token := bearerToken(r)
	if token == "" {
		writeError(w, http.StatusUnauthorized, "delivery_auth_required", "Open your delivery link to continue.")
		return
	}
	var item supportAttachment
	var key string
	err := a.db.QueryRow(r.Context(), `SELECT `+supportAttachmentFieldsSQL+`, a.storage_key
		FROM support_ticket_attachments a
		JOIN support_tickets t ON t.id=a.ticket_id AND t.tenant_id=a.tenant_id
		JOIN entitlements e ON e.id=t.entitlement_id AND e.tenant_id=t.tenant_id AND e.status='ACTIVE' AND e.valid_until>NOW()
		JOIN tenants tenant ON tenant.id=e.tenant_id AND tenant.status='ACTIVE'
		WHERE a.id=$1 AND e.access_token_hash=$2`, chi.URLParam(r, "attachmentID"), hashToken(token)).Scan(&item.ID, &item.TicketID, &item.MessageID, &item.FileName, &item.ContentType, &item.SizeBytes, &item.AuthorKind, &item.CreatedAt, &key)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "attachment_not_found", "This attachment was not found.")
		return
	}
	if err != nil {
		a.logError(r, "load buyer support attachment failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The attachment could not be downloaded.")
		return
	}
	a.serveSupportAttachment(w, r, item, key)
}

// downloadOperatorSupportAttachment streams one attachment inside the operator
// session tenant; cross-tenant ids are indistinguishable from missing ones.
func (a *App) downloadOperatorSupportAttachment(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	var item supportAttachment
	var key string
	err := a.db.QueryRow(r.Context(), `SELECT `+supportAttachmentFieldsSQL+`, a.storage_key FROM support_ticket_attachments a WHERE a.id=$1 AND a.tenant_id=$2`, chi.URLParam(r, "attachmentID"), identity.TenantID).Scan(&item.ID, &item.TicketID, &item.MessageID, &item.FileName, &item.ContentType, &item.SizeBytes, &item.AuthorKind, &item.CreatedAt, &key)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "attachment_not_found", "This attachment was not found.")
		return
	}
	if err != nil {
		a.logError(r, "load operator support attachment failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The attachment could not be downloaded.")
		return
	}
	a.serveSupportAttachment(w, r, item, key)
}

func (a *App) serveSupportAttachment(w http.ResponseWriter, r *http.Request, item supportAttachment, storageKey string) {
	storagePath, validPath := safeStoragePath(a.cfg.StorageDir, storageKey)
	if !validPath {
		writeError(w, http.StatusInternalServerError, "attachment_path_invalid", "The attachment could not be downloaded.")
		return
	}
	file, err := os.Open(storagePath)
	if err != nil {
		a.logError(r, "open support attachment failed", err)
		writeError(w, http.StatusNotFound, "attachment_unavailable", "The attachment is temporarily unavailable.")
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		if err != nil {
			a.logError(r, "inspect support attachment failed", err)
		}
		writeError(w, http.StatusNotFound, "attachment_unavailable", "The attachment is temporarily unavailable.")
		return
	}
	w.Header().Set("Content-Type", item.ContentType)
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.Header().Set("Content-Disposition", supportAttachmentDisposition(item.FileName))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	http.ServeContent(w, r, "", info.ModTime(), file)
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
	r.Post("/support/tickets/{ticketID}/attachments", a.uploadBuyerSupportAttachment)
	r.Get("/support/attachments/{attachmentID}", a.downloadBuyerSupportAttachment)
}

// mountOperatorSupportRoutes registers the tenant support inbox. It must be
// mounted inside the operator sub-router that already requires a session.
func (a *App) mountOperatorSupportRoutes(r chi.Router) {
	r.With(a.requirePermission(permissionSupportRead)).Get("/support/tickets", a.listOperatorSupportTickets)
	r.With(a.requirePermission(permissionSupportRead)).Get("/support/tickets/{ticketID}", a.operatorSupportTicket)
	r.With(a.requirePermission(permissionSupportRead)).Get("/support/attachments/{attachmentID}", a.downloadOperatorSupportAttachment)
	r.With(a.requirePermission(permissionSupportManage)).Post("/support/tickets/{ticketID}/messages", a.replyOperatorSupportTicket)
	r.With(a.requirePermission(permissionSupportManage)).Post("/support/tickets/{ticketID}/attachments", a.uploadOperatorSupportAttachment)
	r.With(a.requirePermission(permissionSupportManage)).Patch("/support/tickets/{ticketID}", a.updateOperatorSupportTicket)
}
