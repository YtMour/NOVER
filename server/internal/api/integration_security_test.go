//go:build integration

package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

// TestIntegrationSecurityMatrix is the v0.8.0 tenant isolation negative matrix.
//
// Two synthetic tenants each get an OWNER operator created directly in the
// database (tenants + operator_users + tenant_memberships). Tenant A builds one
// complete delivery fixture: product, draft release, asset, redemption code,
// entitlement, buyer support ticket with an attachment, and one recorded
// download. Tenant B then tries every cross-tenant operation it can reach and
// must be answered with 404 (the API never confirms that another tenant's row
// exists); afterwards the test re-reads the rows to prove B changed nothing.
// It closes with the audit export contract: JSON and CSV only ever contain the
// session tenant, invalid filters return 400 invalid_audit_export, and the CSV
// header/escaping match the documented shape.
func TestIntegrationSecurityMatrix(t *testing.T) {
	_, pool, client := newIntegrationServer(t)
	ctx := context.Background()
	suffix := time.Now().UnixNano()

	const (
		operatorPath   = "/api/v1/cp-7f3c"
		tenantPassword = "integration-security-password"
	)
	tenantA := fmt.Sprintf("int-sec-a-%d", suffix)
	tenantB := fmt.Sprintf("int-sec-b-%d", suffix)
	usernameA := fmt.Sprintf("intseca%d", suffix)
	usernameB := fmt.Sprintf("intsecb%d", suffix)

	userA, _ := createIsolationTenant(t, ctx, pool, tenantA, "Isolation Space A", usernameA, tenantPassword)
	userB, _ := createIsolationTenant(t, ctx, pool, tenantB, "Isolation Space B", usernameB, tenantPassword)

	// Cleanups are LIFO: the product fixture is removed before the operators,
	// and the operators before the tenants. cleanupIntegrationProduct also
	// removes tenant A's entitlements/codes/tickets/download events.
	t.Cleanup(func() { cleanupIsolationTenant(ctx, t, pool, tenantA) })
	t.Cleanup(func() { cleanupIsolationTenant(ctx, t, pool, tenantB) })
	t.Cleanup(func() { cleanupIntegrationUser(ctx, t, pool, userA, usernameA) })
	t.Cleanup(func() { cleanupIntegrationUser(ctx, t, pool, userB, usernameB) })

	loginA := client.login(usernameA, tenantPassword)
	tokenA := loginA.AccessToken
	if loginA.Session.TenantID != tenantA {
		t.Fatalf("tenant A session tenant_id = %q, want %q", loginA.Session.TenantID, tenantA)
	}
	loginB := client.login(usernameB, tenantPassword)
	tokenB := loginB.AccessToken
	if loginB.Session.TenantID != tenantB {
		t.Fatalf("tenant B session tenant_id = %q, want %q", loginB.Session.TenantID, tenantB)
	}

	// --- tenant A fixture: product -> release -> asset -> code -> buyer -----
	productName := fmt.Sprintf("Isolation product %d", suffix)
	var product struct {
		ID string `json:"id"`
	}
	if status := client.requestJSON(http.MethodPost, operatorPath+"/products", map[string]any{
		"name":           productName,
		"description":    "tenant isolation matrix",
		"detail":         "tenant isolation matrix",
		"highlights":     []string{"one"},
		"license_terms":  "integration license",
		"requirements":   "Go",
		"support_period": "30 days",
		"update_policy":  "LIFETIME",
		"update_until":   nil,
		"status":         "DRAFT",
	}, tokenA, &product); status != http.StatusCreated {
		t.Fatalf("tenant A create product status = %d", status)
	}
	productID := product.ID
	t.Cleanup(func() { cleanupIntegrationProduct(ctx, t, pool, productID) })

	var release struct {
		ID string `json:"id"`
	}
	if status := client.requestJSON(http.MethodPost, operatorPath+"/products/"+productID+"/releases", map[string]string{"version": "1.0.0", "changelog": "isolation fixture"}, tokenA, &release); status != http.StatusCreated {
		t.Fatalf("tenant A create release status = %d", status)
	}
	releaseID := release.ID
	assetID := uploadIntegrationAsset(t, client, tokenA, productID, releaseID, "isolation.txt", []byte("tenant isolation payload "+fmt.Sprint(suffix)))
	if assetID == "" {
		t.Fatal("tenant A asset upload did not return an id")
	}
	if status := client.requestJSON(http.MethodPost, operatorPath+"/products/"+productID+"/status", map[string]string{"status": "ACTIVE"}, tokenA, nil); status != http.StatusOK {
		t.Fatalf("tenant A activate product status = %d", status)
	}
	if status := client.requestJSON(http.MethodPost, operatorPath+"/products/"+productID+"/releases/"+releaseID+"/status", map[string]string{"status": "PUBLISHED"}, tokenA, nil); status != http.StatusOK {
		t.Fatalf("tenant A publish release status = %d", status)
	}

	var issued struct {
		Codes []string `json:"codes"`
	}
	if status := client.requestJSON(http.MethodPost, operatorPath+"/products/"+productID+"/codes", map[string]any{
		"count": 1, "code_ttl_days": 7, "access_days": 30, "max_downloads": 5, "release_id": releaseID,
	}, tokenA, &issued); status != http.StatusCreated || len(issued.Codes) != 1 {
		t.Fatalf("tenant A issue codes status = %d", status)
	}
	var redeemed struct {
		AccessToken string `json:"access_token"`
	}
	if status := client.requestJSON(http.MethodPost, "/api/v1/redeem", map[string]string{"code": issued.Codes[0]}, "", &redeemed); status != http.StatusCreated || redeemed.AccessToken == "" {
		t.Fatalf("tenant A redeem status = %d", status)
	}
	buyerToken := redeemed.AccessToken

	var entitlementID, codeID string
	if err := pool.QueryRow(ctx, `SELECT id FROM entitlements WHERE tenant_id=$1 AND product_id=$2 ORDER BY created_at DESC LIMIT 1`, tenantA, productID).Scan(&entitlementID); err != nil {
		t.Fatalf("load tenant A entitlement: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT id FROM redeem_codes WHERE tenant_id=$1 AND product_id=$2 ORDER BY created_at DESC LIMIT 1`, tenantA, productID).Scan(&codeID); err != nil {
		t.Fatalf("load tenant A redemption code: %v", err)
	}

	// Buyer opens a ticket (this also triggers tenant A's TICKET_CREATED
	// notification) and uploads one attachment.
	var createdTicket struct {
		Ticket supportTicket `json:"ticket"`
	}
	if status := client.requestJSON(http.MethodPost, "/api/v1/support/tickets", map[string]string{
		"category": "DOWNLOAD", "subject": fmt.Sprintf("隔离测试工单 %d", suffix), "message": "跨租户测试夹具。",
	}, buyerToken, &createdTicket); status != http.StatusCreated || createdTicket.Ticket.ID == "" {
		t.Fatalf("tenant A create support ticket status = %d", status)
	}
	ticketID := createdTicket.Ticket.ID
	t.Cleanup(func() { cleanupIntegrationSupportTicket(ctx, t, pool, ticketID) })

	attachmentStatus, attachmentBody := uploadSupportAttachment(t, client, "/api/v1/support/tickets/"+ticketID+"/attachments", buyerToken, "隔离附件.png", integrationPNGPayload())
	if attachmentStatus != http.StatusCreated {
		t.Fatalf("tenant A upload attachment status=%d body=%s", attachmentStatus, attachmentBody)
	}
	var uploaded struct {
		Attachment supportAttachment `json:"attachment"`
	}
	if err := json.Unmarshal(attachmentBody, &uploaded); err != nil {
		t.Fatalf("decode tenant A attachment: %v", err)
	}
	attachmentID := uploaded.Attachment.ID
	if attachmentID == "" {
		t.Fatal("tenant A attachment upload did not return an id")
	}

	// Record one successful download so the trace query has a row to hide.
	var delivery struct {
		Assets []struct {
			ID string `json:"id"`
		} `json:"assets"`
	}
	if status := client.requestJSON(http.MethodGet, "/api/v1/delivery", nil, buyerToken, &delivery); status != http.StatusOK || len(delivery.Assets) == 0 {
		t.Fatalf("tenant A delivery status=%d assets=%d", status, len(delivery.Assets))
	}
	var downloadTicket struct {
		URL string `json:"url"`
	}
	if status := client.requestJSON(http.MethodPost, "/api/v1/assets/"+delivery.Assets[0].ID+"/ticket", nil, buyerToken, &downloadTicket); status != http.StatusCreated || downloadTicket.URL == "" {
		t.Fatalf("tenant A download ticket status = %d", status)
	}
	downloadResponse, err := http.Get(client.base + downloadTicket.URL)
	if err != nil {
		t.Fatalf("tenant A download failed: %v", err)
	}
	_, _ = io.Copy(io.Discard, downloadResponse.Body)
	downloadResponse.Body.Close()
	if downloadResponse.StatusCode != http.StatusOK {
		t.Fatalf("tenant A download status = %d", downloadResponse.StatusCode)
	}

	var notificationID string
	if err := pool.QueryRow(ctx, `SELECT id FROM operator_notifications WHERE tenant_id=$1 AND resource_type='support_ticket' AND resource_id=$2 AND kind='TICKET_CREATED' ORDER BY created_at DESC LIMIT 1`, tenantA, ticketID).Scan(&notificationID); err != nil {
		t.Fatalf("load tenant A ticket notification: %v", err)
	}

	// --- tenant B must not read tenant A's data ----------------------------
	var productList struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if status := client.requestJSON(http.MethodGet, operatorPath+"/products", nil, tokenB, &productList); status != http.StatusOK {
		t.Fatalf("tenant B list products status = %d", status)
	}
	for _, item := range productList.Items {
		if item.ID == productID {
			t.Fatalf("tenant B product list leaked tenant A product %q", productID)
		}
	}

	// The release list is filtered by tenant_id in SQL, so a foreign product id
	// yields an empty 200 list rather than a 404. Assert no rows leak either way.
	var releaseList struct {
		ProductID string `json:"product_id"`
		Items     []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if status := client.requestJSON(http.MethodGet, operatorPath+"/products/"+productID+"/releases", nil, tokenB, &releaseList); status != http.StatusNotFound {
		t.Fatalf("tenant B release list status=%d, want 404 (cross-tenant product must look missing)", status)
	}

	// expectCrossTenant performs one request with the tenant B session and
	// asserts the status plus error code. Cross-tenant rows must look missing.
	expectCrossTenant := func(label, method, path string, requestBody any, wantStatus int, wantCode string) {
		t.Helper()
		status, payload := client.request(method, path, requestBody, tokenB)
		expectAPICode(t, label, status, payload, wantStatus, wantCode)
	}

	expectCrossTenant("tenant B list tenant A asset inventory", http.MethodGet, operatorPath+"/products/"+productID+"/assets", nil, http.StatusNotFound, "product_not_found")
	expectCrossTenant("tenant B list tenant A product images", http.MethodGet, operatorPath+"/products/"+productID+"/images", nil, http.StatusNotFound, "product_not_found")
	expectCrossTenant("tenant B update tenant A product", http.MethodPut, operatorPath+"/products/"+productID, map[string]any{
		"name":           "cross tenant rename",
		"description":    "should not apply",
		"detail":         "should not apply",
		"highlights":     []string{"one"},
		"license_terms":  "should not apply",
		"requirements":   "should not apply",
		"support_period": "30 days",
		"update_policy":  "LIFETIME",
		"update_until":   nil,
	}, http.StatusNotFound, "product_not_found")
	expectCrossTenant("tenant B change tenant A product status", http.MethodPost, operatorPath+"/products/"+productID+"/status", map[string]string{"status": "ARCHIVED"}, http.StatusNotFound, "product_not_found")
	expectCrossTenant("tenant B change tenant A release status", http.MethodPost, operatorPath+"/products/"+productID+"/releases/"+releaseID+"/status", map[string]string{"status": "ARCHIVED"}, http.StatusNotFound, "release_not_found")
	expectCrossTenant("tenant B delete tenant A asset", http.MethodDelete, operatorPath+"/products/"+productID+"/assets/"+assetID, nil, http.StatusNotFound, "asset_not_found")

	// --- and tenant B must not act on tenant A's code / tickets ------------
	expectCrossTenant("tenant B refund tenant A redemption code", http.MethodPost, operatorPath+"/codes/"+codeID+"/action", map[string]string{"action": "REFUND", "reason": "cross tenant refund"}, http.StatusNotFound, "code_not_found")
	expectCrossTenant("tenant B read tenant A support ticket", http.MethodGet, operatorPath+"/support/tickets/"+ticketID, nil, http.StatusNotFound, "ticket_not_found")
	expectCrossTenant("tenant B reply to tenant A support ticket", http.MethodPost, operatorPath+"/support/tickets/"+ticketID+"/messages", map[string]string{"message": "cross tenant reply"}, http.StatusNotFound, "ticket_not_found")
	expectCrossTenant("tenant B download tenant A attachment", http.MethodGet, operatorPath+"/support/attachments/"+attachmentID, nil, http.StatusNotFound, "attachment_not_found")

	// --- notifications: other tenant's events are invisible ---------------
	var notificationPage struct {
		Items  []operatorNotification `json:"items"`
		Total  int                    `json:"total"`
		Unread int                    `json:"unread"`
	}
	if status := client.requestJSON(http.MethodGet, operatorPath+"/notifications?limit=50", nil, tokenB, &notificationPage); status != http.StatusOK {
		t.Fatalf("tenant B list notifications status = %d", status)
	}
	for _, item := range notificationPage.Items {
		if item.ResourceID == ticketID {
			t.Fatalf("tenant B notification list leaked tenant A ticket %q", ticketID)
		}
	}
	var unreadAfter int
	if status := client.requestJSON(http.MethodPost, operatorPath+"/notifications/read", map[string]any{"ids": []string{notificationID}}, tokenB, &notificationPage); status != http.StatusOK {
		t.Fatalf("tenant B mark tenant A notification read status = %d", status)
	}
	unreadAfter = notificationPage.Unread
	var readAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT read_at FROM operator_notifications WHERE id=$1 AND tenant_id=$2`, notificationID, tenantA).Scan(&readAt); err != nil {
		t.Fatalf("load tenant A notification after tenant B read attempt: %v", err)
	}
	if readAt != nil {
		t.Fatalf("tenant B marked tenant A notification %q read (tenant B unread=%d)", notificationID, unreadAfter)
	}

	// --- download trace: other tenant's entitlement yields nothing ---------
	var tenantBTrace struct {
		Items []operatorDownloadRecord `json:"items"`
		Total int                      `json:"total"`
	}
	if status := client.requestJSON(http.MethodGet, operatorPath+"/downloads?entitlement_id="+url.QueryEscape(entitlementID), nil, tokenB, &tenantBTrace); status != http.StatusOK {
		t.Fatalf("tenant B download trace status = %d", status)
	}
	if tenantBTrace.Total != 0 || len(tenantBTrace.Items) != 0 {
		t.Fatalf("tenant B download trace leaked tenant A entitlement %q: %#v", entitlementID, tenantBTrace)
	}
	var tenantATrace struct {
		Items []operatorDownloadRecord `json:"items"`
		Total int                      `json:"total"`
	}
	if status := client.requestJSON(http.MethodGet, operatorPath+"/downloads?entitlement_id="+url.QueryEscape(entitlementID), nil, tokenA, &tenantATrace); status != http.StatusOK || tenantATrace.Total < 1 {
		t.Fatalf("tenant A download trace status=%d total=%d, want the recorded download", status, tenantATrace.Total)
	}

	// --- nothing tenant B attempted actually mutated tenant A --------------
	var productNameAfter, productStatusAfter string
	if err := pool.QueryRow(ctx, `SELECT name, status FROM products WHERE id=$1 AND tenant_id=$2`, productID, tenantA).Scan(&productNameAfter, &productStatusAfter); err != nil {
		t.Fatalf("reload tenant A product: %v", err)
	}
	if productNameAfter != productName || productStatusAfter != "ACTIVE" {
		t.Fatalf("tenant A product changed after tenant B attempts: name=%q status=%q", productNameAfter, productStatusAfter)
	}
	var releaseStatusAfter string
	if err := pool.QueryRow(ctx, `SELECT status FROM product_releases WHERE id=$1 AND tenant_id=$2`, releaseID, tenantA).Scan(&releaseStatusAfter); err != nil {
		t.Fatalf("reload tenant A release: %v", err)
	}
	if releaseStatusAfter != "PUBLISHED" {
		t.Fatalf("tenant A release status = %q after tenant B attempt, want PUBLISHED", releaseStatusAfter)
	}
	var assetCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM assets WHERE id=$1 AND tenant_id=$2`, assetID, tenantA).Scan(&assetCount); err != nil {
		t.Fatalf("reload tenant A asset: %v", err)
	}
	if assetCount != 1 {
		t.Fatalf("tenant A asset %q is gone after tenant B delete attempt", assetID)
	}
	var codeStatusAfter, entitlementStatusAfter string
	if err := pool.QueryRow(ctx, `SELECT rc.status, COALESCE(e.status, '') FROM redeem_codes rc LEFT JOIN entitlements e ON e.id=rc.entitlement_id AND e.tenant_id=rc.tenant_id WHERE rc.id=$1 AND rc.tenant_id=$2`, codeID, tenantA).Scan(&codeStatusAfter, &entitlementStatusAfter); err != nil {
		t.Fatalf("reload tenant A code/entitlement: %v", err)
	}
	if codeStatusAfter != "REDEEMED" || entitlementStatusAfter != "ACTIVE" {
		t.Fatalf("tenant A code/entitlement changed after tenant B refund attempt: code=%q entitlement=%q", codeStatusAfter, entitlementStatusAfter)
	}
	var messageCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM support_ticket_messages WHERE tenant_id=$1 AND ticket_id=$2`, tenantA, ticketID).Scan(&messageCount); err != nil {
		t.Fatalf("reload tenant A ticket messages: %v", err)
	}
	if messageCount != 1 {
		t.Fatalf("tenant A ticket message count = %d after tenant B reply attempt, want 1", messageCount)
	}
	// The buyer link still works, so tenant B's attempts did not disturb A.
	if status := client.requestJSON(http.MethodGet, "/api/v1/delivery", nil, buyerToken, nil); status != http.StatusOK {
		t.Fatalf("tenant A buyer delivery status = %d after tenant B attempts", status)
	}

	// --- audit export: tenant scoped, correct shapes, strict filters -------
	insertAuditProbe := func(tenantID, probeID string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO admin_events (id, tenant_id, actor, action, resource_type, resource_id, metadata_json) VALUES ($1,$2,'integration-security','SECURITY_MATRIX_PROBE','isolation_probe',$3,jsonb_build_object('probe',$3::text))`, "evt-"+probeID, tenantID, probeID); err != nil {
			t.Fatalf("insert audit probe %q: %v", probeID, err)
		}
	}
	probeA := fmt.Sprintf("int-sec-probe-a-%d", suffix)
	probeB := fmt.Sprintf("int-sec-probe-b-%d", suffix)
	insertAuditProbe(tenantA, probeA)
	insertAuditProbe(tenantB, probeB)

	// app.go already mounts mountOperatorAuditExportRoutes inside the operator
	// group, so the export assertions below exercise the real wiring.
	exportClient := client

	var tenantAEventCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM admin_events WHERE tenant_id=$1`, tenantA).Scan(&tenantAEventCount); err != nil {
		t.Fatalf("count tenant A audit events: %v", err)
	}
	var tenantBEventCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM admin_events WHERE tenant_id=$1`, tenantB).Scan(&tenantBEventCount); err != nil {
		t.Fatalf("count tenant B audit events: %v", err)
	}

	status, headers, body := auditExportRequest(t, exportClient, tokenA, "?format=json&limit=5000")
	expectAPICode(t, "tenant A JSON audit export", status, body, http.StatusOK, "")
	var exportPage struct {
		Items []auditExportItem `json:"items"`
		Total int               `json:"total"`
		From  *string           `json:"from"`
		To    *string           `json:"to"`
	}
	if err := json.Unmarshal(body, &exportPage); err != nil {
		t.Fatalf("decode tenant A audit export: %v (body=%s)", err, body)
	}
	if exportPage.Total != tenantAEventCount || len(exportPage.Items) != tenantAEventCount {
		t.Fatalf("tenant A audit export total=%d items=%d, want %d", exportPage.Total, len(exportPage.Items), tenantAEventCount)
	}
	if exportPage.From != nil || exportPage.To != nil {
		t.Fatalf("tenant A audit export bounds = %v..%v, want null", exportPage.From, exportPage.To)
	}
	var previous time.Time
	var sawProbeA bool
	for index, item := range exportPage.Items {
		if index > 0 && item.CreatedAt.After(previous) {
			t.Fatalf("tenant A audit export is not newest-first at index %d", index)
		}
		previous = item.CreatedAt
		if item.ResourceID == probeB {
			t.Fatalf("tenant A audit export contains tenant B data: %#v", item)
		}
		if item.ResourceID == probeA {
			sawProbeA = true
		}
	}
	if !sawProbeA {
		t.Fatalf("tenant A audit export is missing its own probe %q", probeA)
	}

	status, headers, body = auditExportRequest(t, exportClient, tokenA, "?format=csv&limit=5000")
	expectAPICode(t, "tenant A CSV audit export", status, body, http.StatusOK, "")
	if contentType := headers.Get("Content-Type"); contentType != "text/csv; charset=utf-8" {
		t.Fatalf("CSV content type = %q", contentType)
	}
	disposition := headers.Get("Content-Disposition")
	wantDisposition := `attachment; filename="audit-events-` + time.Now().UTC().Format("20060102") + `.csv"`
	if disposition != wantDisposition {
		t.Fatalf("CSV content disposition = %q, want %q", disposition, wantDisposition)
	}
	records, err := csv.NewReader(strings.NewReader(string(body))).ReadAll()
	if err != nil {
		t.Fatalf("parse CSV audit export: %v (%s)", err, body)
	}
	if len(records) != tenantAEventCount+1 {
		t.Fatalf("CSV row count = %d, want %d (header plus one row per event)", len(records), tenantAEventCount+1)
	}
	wantHeader := []string{"created_at", "actor", "action", "resource_type", "resource_id", "metadata_json"}
	for index, column := range wantHeader {
		if records[0][index] != column {
			t.Fatalf("CSV header[%d] = %q, want %q", index, records[0][index], column)
		}
	}
	if _, err := time.Parse(time.RFC3339, records[1][0]); err != nil {
		t.Fatalf("CSV created_at %q is not RFC3339: %v", records[1][0], err)
	}
	probeRowFound := false
	for _, record := range records[1:] {
		if strings.Contains(record[5], `"probe"`) && record[4] == probeA {
			probeRowFound = true
		}
		if record[4] == probeB {
			t.Fatalf("tenant A CSV export contains tenant B probe row: %#v", record)
		}
	}
	if !probeRowFound {
		t.Fatalf("tenant A CSV export is missing its own probe row %q", probeA)
	}

	status, _, body = auditExportRequest(t, exportClient, tokenB, "?format=json&limit=5000")
	expectAPICode(t, "tenant B JSON audit export", status, body, http.StatusOK, "")
	exportPage.Items = nil
	exportPage.Total = -1
	exportPage.From = nil
	exportPage.To = nil
	if err := json.Unmarshal(body, &exportPage); err != nil {
		t.Fatalf("decode tenant B audit export: %v (%s)", err, body)
	}
	if exportPage.Total != tenantBEventCount {
		t.Fatalf("tenant B audit export total = %d, want %d", exportPage.Total, tenantBEventCount)
	}
	if strings.Contains(string(body), probeA) || strings.Contains(string(body), ticketID) {
		t.Fatalf("tenant B audit export leaked tenant A ids: %s", body)
	}

	// Bounds: a future from yields an empty page; the JSON envelope echoes the
	// normalized RFC3339 bound.
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	status, _, body = auditExportRequest(t, exportClient, tokenA, "?format=json&from="+url.QueryEscape(future))
	expectAPICode(t, "tenant A future-bounded audit export", status, body, http.StatusOK, "")
	exportPage.Total = -1
	exportPage.Items = nil
	if err := json.Unmarshal(body, &exportPage); err != nil {
		t.Fatalf("decode bounded audit export: %v (%s)", err, body)
	}
	if exportPage.Total != 0 || len(exportPage.Items) != 0 {
		t.Fatalf("future-bounded audit export total=%d items=%d, want empty", exportPage.Total, len(exportPage.Items))
	}
	if exportPage.From == nil || *exportPage.From != future {
		t.Fatalf("future-bounded audit export from = %v, want %q", exportPage.From, future)
	}

	// Invalid filters are rejected with one stable code.
	for _, query := range []string{
		"?format=xml",
		"?limit=5001",
		"?limit=nope",
		"?from=2026-11-30T00:00:00Z&to=2026-11-01T00:00:00Z",
		"?from=2026-11-01",
	} {
		status, _, body = auditExportRequest(t, exportClient, tokenA, query)
		expectAPICode(t, "audit export rejected "+query, status, body, http.StatusBadRequest, "invalid_audit_export")
	}

	// The endpoint requires an operator session and audit.read.
	status, _, body = auditExportRequest(t, exportClient, "", "?format=json")
	expectAPICode(t, "unauthenticated audit export", status, body, http.StatusUnauthorized, "operator_auth_required")
}

// createIsolationTenant inserts one ACTIVE tenant, one operator user, and one
// OWNER membership directly so the negative matrix can start from two truly
// independent tenants without depending on the invitation workflow.
func createIsolationTenant(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tenantID, tenantName, username, password string) (userID, membershipID string) {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash isolation password: %v", err)
	}
	userID = tenantID + "-user"
	membershipID = tenantID + "-membership"
	if _, err := pool.Exec(ctx, `INSERT INTO tenants (id, name, slug) VALUES ($1,$2,$3)`, tenantID, tenantName, tenantID); err != nil {
		t.Fatalf("insert tenant %q: %v", tenantID, err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO operator_users (id, username, display_name, password_hash) VALUES ($1,$2,$3,$4)`, userID, username, tenantName+" Operator", string(hash)); err != nil {
		t.Fatalf("insert operator user %q: %v", username, err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO tenant_memberships (id, tenant_id, user_id, role, status) VALUES ($1,$2,$3,'OWNER','ACTIVE')`, membershipID, tenantID, userID); err != nil {
		t.Fatalf("insert tenant membership for %q: %v", tenantID, err)
	}
	return userID, membershipID
}

// cleanupIsolationTenant removes every tenant-scoped row this test created.
// Product/release/entitlement rows are already gone by the time it runs.
func cleanupIsolationTenant(ctx context.Context, t *testing.T, pool *pgxpool.Pool, tenantID string) {
	t.Helper()
	statements := []string{
		`DELETE FROM operator_notifications WHERE tenant_id=$1`,
		`DELETE FROM admin_events WHERE tenant_id=$1`,
		`DELETE FROM download_events WHERE tenant_id=$1`,
		`DELETE FROM download_tickets WHERE tenant_id=$1`,
		`DELETE FROM support_ticket_attachments WHERE tenant_id=$1`,
		`DELETE FROM support_ticket_messages WHERE tenant_id=$1`,
		`DELETE FROM support_tickets WHERE tenant_id=$1`,
		`DELETE FROM operator_sessions WHERE tenant_id=$1`,
		`DELETE FROM tenant_memberships WHERE tenant_id=$1`,
		`DELETE FROM tenants WHERE id=$1`,
	}
	for _, statement := range statements {
		if _, err := pool.Exec(ctx, statement, tenantID); err != nil {
			t.Logf("cleanup isolation tenant %q failed: %v", tenantID, err)
		}
	}
}

// auditExportRequest performs one raw export request so the test can inspect
// the Content-Type/Content-Disposition headers and the CSV body.
func auditExportRequest(t *testing.T, client *testClient, token, query string) (int, http.Header, []byte) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, client.base+"/api/v1/cp-7f3c/audit-events/export"+query, nil)
	if err != nil {
		t.Fatalf("build audit export request: %v", err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("audit export request %q failed: %v", query, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read audit export response: %v", err)
	}
	return response.StatusCode, response.Header.Clone(), body
}

// expectAPICode asserts a status plus the snake_case error code contract. The
// label makes a cross-tenant failure report actionable without extra logging.
func expectAPICode(t *testing.T, label string, status int, body []byte, wantStatus int, wantCode string) {
	t.Helper()
	if status != wantStatus {
		t.Fatalf("%s: status = %d, want %d; body = %s", label, status, wantStatus, strings.TrimSpace(string(body)))
	}
	if wantCode != "" && !strings.Contains(string(body), `"code":"`+wantCode+`"`) {
		t.Fatalf("%s: body does not contain code %q: %s", label, wantCode, strings.TrimSpace(string(body)))
	}
}
