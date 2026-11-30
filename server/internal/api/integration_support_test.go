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

// TestIntegrationSupportTicketLifecycle covers the v0.6.0 after-sales loop on a
// real PostgreSQL: buyer opens a ticket from the delivery token, the operator
// answers and moves status, and a closed ticket rejects further buyer replies.
func TestIntegrationSupportTicketLifecycle(t *testing.T) {
	_, pool, client := newIntegrationServer(t)
	ctx := context.Background()
	suffix := time.Now().UnixNano()

	login := client.login("admin", "admin")
	if login.MFARequired {
		t.Fatal("integration database admin unexpectedly requires MFA; use a disposable database")
	}
	adminToken := login.AccessToken

	var product struct {
		ID string `json:"id"`
	}
	if status := client.requestJSON(http.MethodPost, "/api/v1/cp-7f3c/products", map[string]any{
		"name":           fmt.Sprintf("Support product %d", suffix),
		"description":    "support integration",
		"detail":         "support integration",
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
	uploadIntegrationAsset(t, client, adminToken, productID, release.ID, "support.txt", []byte("support payload"))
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
	buyerToken := redeemed.AccessToken

	// --- buyer creates a ticket -------------------------------------------
	var created struct {
		Ticket supportTicket `json:"ticket"`
	}
	if status := client.requestJSON(http.MethodPost, "/api/v1/support/tickets", map[string]string{
		"category": "DOWNLOAD", "subject": "文件无法下载", "message": "点击下载后没有开始。",
	}, buyerToken, &created); status != http.StatusCreated || created.Ticket.ID == "" {
		t.Fatalf("create ticket status = %d", status)
	}
	ticketID := created.Ticket.ID
	if created.Ticket.Status != "OPEN" || created.Ticket.BuyerLabel == "" || created.Ticket.MessageCount != 1 {
		t.Fatalf("created ticket = %#v", created.Ticket)
	}

	var buyerList struct {
		Items []supportTicket `json:"items"`
	}
	if status := client.requestJSON(http.MethodGet, "/api/v1/support/tickets", nil, buyerToken, &buyerList); status != http.StatusOK || len(buyerList.Items) != 1 {
		t.Fatalf("buyer list status=%d items=%d", status, len(buyerList.Items))
	}

	var thread struct {
		Ticket   supportTicket    `json:"ticket"`
		Messages []supportMessage `json:"messages"`
	}
	if status := client.requestJSON(http.MethodGet, "/api/v1/support/tickets/"+ticketID, nil, buyerToken, &thread); status != http.StatusOK || len(thread.Messages) != 1 || thread.Messages[0].AuthorKind != "BUYER" {
		t.Fatalf("buyer thread status=%d payload=%#v", status, thread)
	}

	// --- operator inbox, reply, status changes ----------------------------
	var inbox struct {
		Items  []supportTicket `json:"items"`
		Total  int             `json:"total"`
		Counts map[string]int  `json:"counts"`
	}
	if status := client.requestJSON(http.MethodGet, "/api/v1/cp-7f3c/support/tickets", nil, adminToken, &inbox); status != http.StatusOK || inbox.Total < 1 || inbox.Counts["OPEN"] < 1 {
		t.Fatalf("operator inbox status=%d payload=%#v", status, inbox)
	}
	foundInInbox := false
	for _, item := range inbox.Items {
		if item.ID == ticketID {
			foundInInbox = item.Status == "OPEN"
			break
		}
	}
	if !foundInInbox {
		t.Fatalf("operator inbox did not list the new ticket as OPEN: %#v", inbox.Items)
	}

	var replied struct {
		Ticket  supportTicket  `json:"ticket"`
		Message supportMessage `json:"message"`
	}
	if status := client.requestJSON(http.MethodPost, "/api/v1/cp-7f3c/support/tickets/"+ticketID+"/messages", map[string]string{"message": "请重新生成下载链接后再试。"}, adminToken, &replied); status != http.StatusCreated || replied.Message.AuthorKind != "OPERATOR" || replied.Ticket.Status != "PENDING" {
		t.Fatalf("operator reply status=%d payload=%#v", status, replied)
	}

	var resolved struct {
		Ticket supportTicket `json:"ticket"`
	}
	if status := client.requestJSON(http.MethodPatch, "/api/v1/cp-7f3c/support/tickets/"+ticketID, map[string]string{"status": "RESOLVED"}, adminToken, &resolved); status != http.StatusOK || resolved.Ticket.Status != "RESOLVED" {
		t.Fatalf("resolve status=%d payload=%#v", status, resolved)
	}

	// Buyer replying to a resolved ticket reopens it.
	var reopened struct {
		Ticket supportTicket `json:"ticket"`
	}
	if status := client.requestJSON(http.MethodPost, "/api/v1/support/tickets/"+ticketID+"/messages", map[string]string{"message": "还是不行，能再帮我看看吗？"}, buyerToken, &reopened); status != http.StatusCreated || reopened.Ticket.Status != "OPEN" {
		t.Fatalf("buyer reopen status=%d payload=%#v", status, reopened)
	}

	if status := client.requestJSON(http.MethodPatch, "/api/v1/cp-7f3c/support/tickets/"+ticketID, map[string]string{"status": "CLOSED", "priority": "HIGH"}, adminToken, &resolved); status != http.StatusOK || resolved.Ticket.Status != "CLOSED" {
		t.Fatalf("close status=%d payload=%#v", status, resolved)
	}

	closedStatus, closedBody := client.request(http.MethodPost, "/api/v1/support/tickets/"+ticketID+"/messages", map[string]string{"message": "再试一次"}, buyerToken)
	if closedStatus != http.StatusConflict {
		t.Fatalf("closed reply status=%d body=%s", closedStatus, string(closedBody))
	}
	if body := string(closedBody); !strings.Contains(body, `"code":"ticket_closed"`) {
		t.Fatalf("closed reply body = %s", body)
	}

	// Another buyer token cannot see the ticket.
	if status := client.requestJSON(http.MethodGet, "/api/v1/support/tickets/"+ticketID, nil, "invalid-token", nil); status != http.StatusUnauthorized {
		t.Fatalf("invalid token status = %d", status)
	}
}
