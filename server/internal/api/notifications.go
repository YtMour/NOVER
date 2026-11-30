package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// Operator notification center (v0.7.0, B line).
//
// Notifications are produced by the database triggers in
// 0009_operator_notifications.sql whenever a support ticket is opened or
// answered by a buyer, an external refund is applied, or a download fails.
// The API is deliberately read-mostly: listing plus one "mark as read" call.
// Read state only writes read_at, rows are never deleted, and the tenant always
// comes from the operator session, never from the request.

const (
	notificationDefaultLimit = 20
	notificationMaxLimit     = 50
	// notificationMarkReadMaxIDs bounds one mark-read call so a client cannot
	// turn the endpoint into an unbounded UPDATE.
	notificationMarkReadMaxIDs = 200
	notificationIDMaxLen       = 128
)

type operatorNotification struct {
	ID           string     `json:"id"`
	Kind         string     `json:"kind"`
	Title        string     `json:"title"`
	Body         string     `json:"body"`
	ResourceType string     `json:"resource_type"`
	ResourceID   string     `json:"resource_id"`
	ReadAt       *time.Time `json:"read_at"`
	CreatedAt    time.Time  `json:"created_at"`
}

type notificationReadInput struct {
	IDs []string `json:"ids"`
	All bool     `json:"all"`
}

// parseNotificationUnreadOnly accepts the truthy spellings a console or a
// script may send. Anything else means "no filter" so an unknown flag never
// turns an otherwise valid request into an error.
func parseNotificationUnreadOnly(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// normalizeNotificationIDs trims, drops empties and duplicates, rejects ids
// longer than the stored column size, and caps the batch. It keeps a stable
// first-seen order so the generated UPDATE is deterministic in tests.
func normalizeNotificationIDs(ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	result := make([]string, 0, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" || len(id) > notificationIDMaxLen {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		result = append(result, id)
		if len(result) >= notificationMarkReadMaxIDs {
			break
		}
	}
	return result
}

// resolveNotificationMarkRead implements the documented "all=true or no ids
// means mark everything" rule. When marking everything, ids are dropped.
func resolveNotificationMarkRead(input notificationReadInput) (markAll bool, ids []string) {
	ids = normalizeNotificationIDs(input.IDs)
	if input.All || len(ids) == 0 {
		return true, nil
	}
	return false, ids
}

// listOperatorNotifications returns newest-first notifications for the session
// tenant. unread_only narrows the page; total/unread always describe the whole
// tenant so the bell can show a stable counter.
func (a *App) listOperatorNotifications(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	limit, offset, err := parsePagination(r, notificationDefaultLimit, notificationMaxLimit)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_pagination", "Use a limit between 1 and 50 and a non-negative offset.")
		return
	}
	unreadOnly := parseNotificationUnreadOnly(r.URL.Query().Get("unread_only"))

	var allCount, unreadCount int
	if err := a.db.QueryRow(r.Context(), `
		SELECT COUNT(*), COUNT(*) FILTER (WHERE read_at IS NULL)
		FROM operator_notifications
		WHERE tenant_id=$1`, identity.TenantID).Scan(&allCount, &unreadCount); err != nil {
		a.logError(r, "count operator notifications failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Notifications could not be loaded.")
		return
	}

	total := allCount
	if unreadOnly {
		total = unreadCount
	}

	rows, err := a.db.Query(r.Context(), `
		SELECT id, kind, title, body, resource_type, resource_id, read_at, created_at
		FROM operator_notifications
		WHERE tenant_id=$1 AND ($2=false OR read_at IS NULL)
		ORDER BY created_at DESC, id DESC
		LIMIT $3 OFFSET $4`, identity.TenantID, unreadOnly, limit, offset)
	if err != nil {
		a.logError(r, "list operator notifications failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Notifications could not be loaded.")
		return
	}
	defer rows.Close()
	items := make([]operatorNotification, 0)
	for rows.Next() {
		var item operatorNotification
		if err := rows.Scan(&item.ID, &item.Kind, &item.Title, &item.Body, &item.ResourceType, &item.ResourceID, &item.ReadAt, &item.CreatedAt); err != nil {
			a.logError(r, "scan operator notification failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "Notifications could not be loaded.")
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		a.logError(r, "iterate operator notifications failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "Notifications could not be loaded.")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"items":    items,
		"total":    total,
		"unread":   unreadCount,
		"limit":    limit,
		"offset":   offset,
		"has_more": offset+len(items) < total,
	})
}

// markOperatorNotificationsRead marks one batch or every unread notification
// for the tenant as read, then reports the remaining unread count.
func (a *App) markOperatorNotificationsRead(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	var input notificationReadInput
	if err := decodeJSON(w, r, &input); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "Send {ids} or {all: true} to mark notifications as read.")
		return
	}
	markAll, ids := resolveNotificationMarkRead(input)

	tx, err := a.db.Begin(r.Context())
	if err != nil {
		a.logError(r, "begin notification read transaction failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The notifications could not be marked as read.")
		return
	}
	defer tx.Rollback(r.Context())
	if markAll {
		if _, err := tx.Exec(r.Context(), `UPDATE operator_notifications SET read_at=NOW() WHERE tenant_id=$1 AND read_at IS NULL`, identity.TenantID); err != nil {
			a.logError(r, "mark all operator notifications read failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "The notifications could not be marked as read.")
			return
		}
	} else {
		if _, err := tx.Exec(r.Context(), `UPDATE operator_notifications SET read_at=NOW() WHERE tenant_id=$1 AND id = ANY($2) AND read_at IS NULL`, identity.TenantID, ids); err != nil {
			a.logError(r, "mark operator notifications read failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "The notifications could not be marked as read.")
			return
		}
	}
	var unread int
	if err := tx.QueryRow(r.Context(), `SELECT COUNT(*) FROM operator_notifications WHERE tenant_id=$1 AND read_at IS NULL`, identity.TenantID).Scan(&unread); err != nil {
		a.logError(r, "count unread operator notifications failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The notifications could not be marked as read.")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		a.logError(r, "commit notification read transaction failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The notifications could not be marked as read.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"unread": unread})
}

// mountOperatorNotificationRoutes registers the tenant notification center.
// The Lead calls it inside the operator sub-router in app.go, next to
// mountOperatorSupportRoutes, so the final paths are
// GET  /api/v1/cp-7f3c/notifications
// POST /api/v1/cp-7f3c/notifications/read.
func (a *App) mountOperatorNotificationRoutes(r chi.Router) {
	r.With(a.requirePermission(permissionActivityRead)).Get("/notifications", a.listOperatorNotifications)
	r.With(a.requirePermission(permissionActivityRead)).Post("/notifications/read", a.markOperatorNotificationsRead)
}
