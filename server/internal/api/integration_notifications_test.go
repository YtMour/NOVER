//go:build integration

package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestIntegrationNotifications covers the v0.7.0 operator notification center
// end to end: the 0009 triggers turn support ticket inserts into notifications,
// the first buyer message does not duplicate TICKET_CREATED, an operator reply
// stays silent, and the read endpoints move rows from unread to read without
// deleting them.
func TestIntegrationNotifications(t *testing.T) {
	_, pool, client := newIntegrationServer(t)
	ctx := context.Background()
	suffix := time.Now().UnixNano()

	login := client.login("admin", "admin")
	if login.MFARequired {
		t.Fatal("integration database admin unexpectedly requires MFA; use a disposable database")
	}
	adminToken := login.AccessToken
	tenantID := login.Session.TenantID
	if tenantID == "" {
		t.Fatal("admin session did not include a tenant")
	}

	// --- product/entitlement fixture (support tickets need an entitlement) --
	var product struct {
		ID string `json:"id"`
	}
	if status := client.requestJSON(http.MethodPost, "/api/v1/cp-7f3c/products", map[string]any{
		"name":           fmt.Sprintf("Notification product %d", suffix),
		"description":    "notification integration",
		"detail":         "notification integration",
		"highlights":     []string{"one"},
		"license_terms":  "integration license",
		"requirements":   "Go",
		"support_period": "30 days",
		"update_policy":  "LIFETIME",
		"update_until":   nil,
		"status":         "DRAFT",
	}, adminToken, &product); status != http.StatusCreated {
		t.Fatalf("create product status = %d", status)
	}
	productID := product.ID
	t.Cleanup(func() { cleanupIntegrationProduct(ctx, t, pool, productID) })

	var release struct {
		ID string `json:"id"`
	}
	if status := client.requestJSON(http.MethodPost, "/api/v1/cp-7f3c/products/"+productID+"/releases", map[string]string{"version": "1.0.0", "changelog": "initial"}, adminToken, &release); status != http.StatusCreated {
		t.Fatalf("create release status = %d", status)
	}
	uploadIntegrationAsset(t, client, adminToken, productID, release.ID, "notify.txt", []byte("notify payload"))
	if status := client.requestJSON(http.MethodPost, "/api/v1/cp-7f3c/products/"+productID+"/status", map[string]string{"status": "ACTIVE"}, adminToken, nil); status != http.StatusOK {
		t.Fatalf("activate product status = %d", status)
	}
	if status := client.requestJSON(http.MethodPost, "/api/v1/cp-7f3c/products/"+productID+"/releases/"+release.ID+"/status", map[string]string{"status": "PUBLISHED"}, adminToken, nil); status != http.StatusOK {
		t.Fatalf("publish release status = %d", status)
	}
	var issued struct {
		Codes []string `json:"codes"`
	}
	if status := client.requestJSON(http.MethodPost, "/api/v1/cp-7f3c/products/"+productID+"/codes", map[string]any{
		"count": 1, "code_ttl_days": 7, "access_days": 30, "max_downloads": 5, "release_id": release.ID,
	}, adminToken, &issued); status != http.StatusCreated || len(issued.Codes) != 1 {
		t.Fatalf("issue codes status = %d", status)
	}
	var redeemed struct {
		AccessToken string `json:"access_token"`
	}
	if status := client.requestJSON(http.MethodPost, "/api/v1/redeem", map[string]string{"code": issued.Codes[0]}, "", &redeemed); status != http.StatusCreated || redeemed.AccessToken == "" {
		t.Fatalf("redeem status = %d", status)
	}
	var entitlementID string
	if err := pool.QueryRow(ctx, `SELECT id FROM entitlements WHERE tenant_id=$1 AND product_id=$2 ORDER BY created_at DESC LIMIT 1`, tenantID, productID).Scan(&entitlementID); err != nil {
		t.Fatalf("load entitlement: %v", err)
	}

	// --- direct SQL inserts so the triggers are the only notification source --
	ticketID := fmt.Sprintf("int-notify-ticket-%d", suffix)
	subject := fmt.Sprintf("通知集成测试工单 %d", suffix)
	if _, err := pool.Exec(ctx, `
		INSERT INTO support_tickets (id, tenant_id, entitlement_id, product_id, category, subject, status, priority, buyer_label)
		VALUES ($1, $2, $3, $4, 'DOWNLOAD', $5, 'OPEN', 'NORMAL', '权益 ···TEST')`,
		ticketID, tenantID, entitlementID, productID, subject); err != nil {
		t.Fatalf("insert support ticket: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, `DELETE FROM operator_notifications WHERE tenant_id=$1 AND resource_id=$2`, tenantID, ticketID); err != nil {
			t.Logf("cleanup notifications failed: %v", err)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM support_ticket_messages WHERE ticket_id=$1`, ticketID); err != nil {
			t.Logf("cleanup ticket messages failed: %v", err)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM support_tickets WHERE id=$1`, ticketID); err != nil {
			t.Logf("cleanup support ticket failed: %v", err)
		}
	})

	insertMessage := func(authorKind, authorLabel, body string, offset int) {
		t.Helper()
		messageID := fmt.Sprintf("%s-msg-%d", ticketID, offset)
		if _, err := pool.Exec(ctx, `
			INSERT INTO support_ticket_messages (id, tenant_id, ticket_id, author_kind, author_label, body)
			VALUES ($1, $2, $3, $4, $5, $6)`, messageID, tenantID, ticketID, authorKind, authorLabel, body); err != nil {
			t.Fatalf("insert %s message: %v", authorKind, err)
		}
	}
	countNotifications := func(kind string) int {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM operator_notifications WHERE tenant_id=$1 AND resource_id=$2 AND kind=$3`, tenantID, ticketID, kind).Scan(&count); err != nil {
			t.Fatalf("count %s notifications: %v", kind, err)
		}
		return count
	}

	// TICKET_CREATED fires once on insert.
	if got := countNotifications("TICKET_CREATED"); got != 1 {
		t.Fatalf("TICKET_CREATED after ticket insert = %d, want 1", got)
	}

	// The first buyer message belongs to the creation flow and must not add a
	// second notification.
	firstBody := "第一条买家消息，不应产生 TICKET_REPLIED。"
	insertMessage("BUYER", "买家", firstBody, 1)
	if got := countNotifications("TICKET_REPLIED"); got != 0 {
		t.Fatalf("TICKET_REPLIED after first buyer message = %d, want 0", got)
	}
	if got := countNotifications("TICKET_CREATED"); got != 1 {
		t.Fatalf("TICKET_CREATED after first buyer message = %d, want 1", got)
	}

	replyBody := "第二条买家回复需要通知运营。" + strings.Repeat("细", 220)
	insertMessage("BUYER", "买家", replyBody, 2)
	if got := countNotifications("TICKET_REPLIED"); got != 1 {
		t.Fatalf("TICKET_REPLIED after second buyer message = %d, want 1", got)
	}

	// --- GET /notifications --------------------------------------------------
	type notificationPage struct {
		Items   []operatorNotification `json:"items"`
		Total   int                    `json:"total"`
		Unread  int                    `json:"unread"`
		Limit   int                    `json:"limit"`
		Offset  int                    `json:"offset"`
		HasMore bool                   `json:"has_more"`
	}
	var page notificationPage
	if status := client.requestJSON(http.MethodGet, "/api/v1/cp-7f3c/notifications", nil, adminToken, &page); status != http.StatusOK {
		t.Fatalf("list notifications status = %d", status)
	}
	if page.Limit != notificationDefaultLimit || page.Offset != 0 {
		t.Fatalf("list notifications pagination = limit %d offset %d", page.Limit, page.Offset)
	}
	if page.Unread < 2 {
		t.Fatalf("list notifications unread = %d, want at least 2", page.Unread)
	}
	if page.Total < page.Unread || page.HasMore != (page.Offset+len(page.Items) < page.Total) {
		t.Fatalf("list notifications totals inconsistent: %#v", page)
	}
	var createdItem, repliedItem *operatorNotification
	for index := range page.Items {
		item := page.Items[index]
		if item.ResourceID != ticketID {
			continue
		}
		if item.ResourceType != "support_ticket" {
			t.Fatalf("notification resource_type = %q, want support_ticket", item.ResourceType)
		}
		switch item.Kind {
		case "TICKET_CREATED":
			createdItem = &page.Items[index]
		case "TICKET_REPLIED":
			repliedItem = &page.Items[index]
		}
	}
	if createdItem == nil || repliedItem == nil {
		t.Fatalf("list notifications missing ticket notifications: %#v", page.Items)
	}
	if !strings.HasPrefix(createdItem.Title, "新售后工单：") || !strings.Contains(createdItem.Title, subject) {
		t.Fatalf("TICKET_CREATED title = %q", createdItem.Title)
	}
	if !strings.Contains(createdItem.Body, "DOWNLOAD") || !strings.Contains(createdItem.Body, subject) {
		t.Fatalf("TICKET_CREATED body = %q", createdItem.Body)
	}
	if createdItem.ReadAt != nil || repliedItem.ReadAt != nil {
		t.Fatalf("fresh notifications should be unread: created=%v replied=%v", createdItem.ReadAt, repliedItem.ReadAt)
	}
	wantReplyBody := []rune(replyBody)
	if len(wantReplyBody) > 200 {
		wantReplyBody = wantReplyBody[:200]
	}
	if repliedItem.Body != string(wantReplyBody) {
		t.Fatalf("TICKET_REPLIED body length = %d, want truncated to 200 characters", len([]rune(repliedItem.Body)))
	}

	// --- unread-only filter and pagination validation ------------------------
	var unreadPage notificationPage
	if status := client.requestJSON(http.MethodGet, "/api/v1/cp-7f3c/notifications?unread_only=true&limit=50", nil, adminToken, &unreadPage); status != http.StatusOK {
		t.Fatalf("list unread notifications status = %d", status)
	}
	if unreadPage.Unread < 2 || unreadPage.Total != unreadPage.Unread {
		t.Fatalf("unread filter totals = %#v", unreadPage)
	}
	for _, item := range unreadPage.Items {
		if item.ReadAt != nil {
			t.Fatalf("unread_only returned a read notification: %#v", item)
		}
	}
	invalidStatus, invalidBody := client.request(http.MethodGet, "/api/v1/cp-7f3c/notifications?limit=51", nil, adminToken)
	if invalidStatus != http.StatusBadRequest || !strings.Contains(string(invalidBody), `"code":"invalid_pagination"`) {
		t.Fatalf("invalid limit status=%d body=%s", invalidStatus, invalidBody)
	}

	// --- mark one notification read -----------------------------------------
	unreadBefore := unreadPage.Unread
	var readResponse struct {
		Unread int `json:"unread"`
	}
	if status := client.requestJSON(http.MethodPost, "/api/v1/cp-7f3c/notifications/read", map[string]any{"ids": []string{createdItem.ID, createdItem.ID, ""}}, adminToken, &readResponse); status != http.StatusOK {
		t.Fatalf("mark notifications read status = %d", status)
	}
	if readResponse.Unread != unreadBefore-1 {
		t.Fatalf("mark ids unread = %d, want %d", readResponse.Unread, unreadBefore-1)
	}
	var readAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT read_at FROM operator_notifications WHERE id=$1`, createdItem.ID).Scan(&readAt); err != nil {
		t.Fatalf("load notification read_at: %v", err)
	}
	if readAt == nil {
		t.Fatal("mark read did not set read_at")
	}

	// --- mark all read -------------------------------------------------------
	if status := client.requestJSON(http.MethodPost, "/api/v1/cp-7f3c/notifications/read", map[string]any{"all": true}, adminToken, &readResponse); status != http.StatusOK {
		t.Fatalf("mark all notifications read status = %d", status)
	}
	if readResponse.Unread != 0 {
		t.Fatalf("mark all unread = %d, want 0", readResponse.Unread)
	}

	// --- operator replies stay silent ---------------------------------------
	insertMessage("OPERATOR", "运营", "运营回复不应产生通知。", 3)
	if got := countNotifications("TICKET_CREATED"); got != 1 {
		t.Fatalf("TICKET_CREATED after operator reply = %d, want 1", got)
	}
	if got := countNotifications("TICKET_REPLIED"); got != 1 {
		t.Fatalf("TICKET_REPLIED after operator reply = %d, want 1", got)
	}

	var finalUnread notificationPage
	if status := client.requestJSON(http.MethodGet, "/api/v1/cp-7f3c/notifications?unread_only=true", nil, adminToken, &finalUnread); status != http.StatusOK {
		t.Fatalf("final unread list status = %d", status)
	}
	if finalUnread.Unread != 0 || len(finalUnread.Items) != 0 || finalUnread.Total != 0 {
		t.Fatalf("final unread page = %#v, want empty", finalUnread)
	}

	// --- unauthenticated access is rejected ---------------------------------
	if status, _ := client.request(http.MethodGet, "/api/v1/cp-7f3c/notifications", nil, ""); status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated list status = %d, want 401", status)
	}
}
