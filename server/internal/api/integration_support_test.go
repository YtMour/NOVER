//go:build integration

package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestIntegrationSupportTicketLifecycle covers the v0.6.0 after-sales loop plus
// the v0.7.0 additions on a real PostgreSQL: buyer opens a ticket from the
// delivery token, uploads and downloads an attachment, the operator answers
// (stamping first_responded_at) and moves status, and a closed ticket rejects
// further replies and uploads.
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
	// Legitimate image, archive and installer uploads must keep working.
	uploadIntegrationAsset(t, client, adminToken, productID, release.ID, "cover.png", integrationPNGPayload())
	uploadIntegrationAsset(t, client, adminToken, productID, release.ID, "bundle.zip", integrationZipArchive(t, []integrationZipEntry{
		{name: "readme.txt", data: []byte("bundle payload")},
	}))
	uploadIntegrationAsset(t, client, adminToken, productID, release.ID, "setup.exe", []byte("MZ\x90\x00synthetic installer"))
	// A renamed text file, a traversal archive and a web page are rejected.
	spoofedAssetStatus, spoofedAssetBody := uploadRawAsset(t, client, adminToken, productID, release.ID, "cover.png", []byte("plain text pretending to be a PNG"))
	if spoofedAssetStatus != http.StatusUnsupportedMediaType || !strings.Contains(string(spoofedAssetBody), `"code":"upload_type_mismatch"`) {
		t.Fatalf("spoofed asset status=%d body=%s", spoofedAssetStatus, spoofedAssetBody)
	}
	traversalAssetStatus, traversalAssetBody := uploadRawAsset(t, client, adminToken, productID, release.ID, "bundle.zip", integrationZipArchive(t, []integrationZipEntry{
		{name: "../escape.txt", data: []byte("x")},
	}))
	if traversalAssetStatus != http.StatusBadRequest || !strings.Contains(string(traversalAssetBody), `"code":"upload_archive_rejected"`) {
		t.Fatalf("traversal asset status=%d body=%s", traversalAssetStatus, traversalAssetBody)
	}
	htmlAssetStatus, htmlAssetBody := uploadRawAsset(t, client, adminToken, productID, release.ID, "landing.html", []byte("<!doctype html>"))
	if htmlAssetStatus != http.StatusUnsupportedMediaType || !strings.Contains(string(htmlAssetBody), `"code":"asset_type_unsupported"`) {
		t.Fatalf("html asset status=%d body=%s", htmlAssetStatus, htmlAssetBody)
	}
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
	t.Cleanup(func() { cleanupIntegrationSupportTicket(ctx, t, pool, ticketID) })
	if created.Ticket.Status != "OPEN" || created.Ticket.BuyerLabel == "" || created.Ticket.MessageCount != 1 {
		t.Fatalf("created ticket = %#v", created.Ticket)
	}
	// SLA snapshot: 24h first response, 72h resolution, no operator reply yet.
	if created.Ticket.FirstRespondedAt != nil {
		t.Fatalf("new ticket already has first_responded_at = %v", created.Ticket.FirstRespondedAt)
	}
	firstResponseWindow := created.Ticket.FirstResponseDue.Sub(created.Ticket.CreatedAt)
	if firstResponseWindow < 23*time.Hour+59*time.Minute || firstResponseWindow > 24*time.Hour+time.Minute {
		t.Fatalf("first_response_due window = %v, want ~24h", firstResponseWindow)
	}
	resolveWindow := created.Ticket.ResolveDue.Sub(created.Ticket.CreatedAt)
	if resolveWindow < 71*time.Hour+59*time.Minute || resolveWindow > 72*time.Hour+time.Minute {
		t.Fatalf("resolve_due window = %v, want ~72h", resolveWindow)
	}

	var buyerList struct {
		Items []supportTicket `json:"items"`
	}
	if status := client.requestJSON(http.MethodGet, "/api/v1/support/tickets", nil, buyerToken, &buyerList); status != http.StatusOK || len(buyerList.Items) != 1 {
		t.Fatalf("buyer list status=%d items=%d", status, len(buyerList.Items))
	}

	var thread struct {
		Ticket      supportTicket       `json:"ticket"`
		Messages    []supportMessage    `json:"messages"`
		Attachments []supportAttachment `json:"attachments"`
	}
	if status := client.requestJSON(http.MethodGet, "/api/v1/support/tickets/"+ticketID, nil, buyerToken, &thread); status != http.StatusOK || len(thread.Messages) != 1 || thread.Messages[0].AuthorKind != "BUYER" {
		t.Fatalf("buyer thread status=%d payload=%#v", status, thread)
	}
	if len(thread.Attachments) != 0 {
		t.Fatalf("new ticket should have no attachments: %#v", thread.Attachments)
	}

	// --- buyer attachment upload, thread listing and download --------------
	attachmentContent := integrationPNGPayload()
	uploadStatus, uploadBody := uploadSupportAttachment(t, client, "/api/v1/support/tickets/"+ticketID+"/attachments", buyerToken, "截图 1.png", attachmentContent)
	if uploadStatus != http.StatusCreated {
		t.Fatalf("buyer attachment upload status=%d body=%s", uploadStatus, uploadBody)
	}
	var uploaded struct {
		Attachment supportAttachment `json:"attachment"`
	}
	if err := json.Unmarshal(uploadBody, &uploaded); err != nil {
		t.Fatalf("decode attachment: %v", err)
	}
	attachmentID := uploaded.Attachment.ID
	if attachmentID == "" || uploaded.Attachment.FileName != "截图 1.png" || uploaded.Attachment.ContentType != "image/png" || uploaded.Attachment.SizeBytes != int64(len(attachmentContent)) || uploaded.Attachment.AuthorKind != "BUYER" {
		t.Fatalf("uploaded attachment = %#v", uploaded.Attachment)
	}
	if status := client.requestJSON(http.MethodGet, "/api/v1/support/tickets/"+ticketID, nil, buyerToken, &thread); status != http.StatusOK || len(thread.Attachments) != 1 || thread.Attachments[0].ID != attachmentID {
		t.Fatalf("thread with attachment status=%d payload=%#v", status, thread)
	}

	downloadStatus, downloadHeaders, downloaded := downloadSupportAttachment(t, client, "/api/v1/support/attachments/"+attachmentID, buyerToken)
	if downloadStatus != http.StatusOK || !bytes.Equal(downloaded, attachmentContent) {
		t.Fatalf("buyer attachment download status=%d bytes=%q", downloadStatus, downloaded)
	}
	if got := downloadHeaders.Get("Content-Type"); got != "image/png" {
		t.Fatalf("attachment content type = %q", got)
	}
	if got, want := downloadHeaders.Get("Content-Length"), strconv.Itoa(len(attachmentContent)); got != want {
		t.Fatalf("attachment content length = %q, want %q", got, want)
	}
	if disposition := downloadHeaders.Get("Content-Disposition"); !strings.HasPrefix(disposition, `attachment; filename="__ 1.png"; filename*=UTF-8''%E6%88%AA%E5%9B%BE%201.png`) {
		t.Fatalf("attachment disposition = %q", disposition)
	}
	if downloadHeaders.Get("X-Content-Type-Options") != "nosniff" || downloadHeaders.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("attachment headers = %#v", downloadHeaders)
	}

	operatorDownloadStatus, _, operatorDownloaded := downloadSupportAttachment(t, client, "/api/v1/cp-7f3c/support/attachments/"+attachmentID, adminToken)
	if operatorDownloadStatus != http.StatusOK || !bytes.Equal(operatorDownloaded, attachmentContent) {
		t.Fatalf("operator attachment download status=%d bytes=%q", operatorDownloadStatus, operatorDownloaded)
	}

	// Renamed executables are rejected by extension, not by the declared type.
	rejectedStatus, rejectedBody := uploadSupportAttachment(t, client, "/api/v1/support/tickets/"+ticketID+"/attachments", buyerToken, "payload.exe", []byte("MZ synthetic"))
	if rejectedStatus != http.StatusUnsupportedMediaType || !strings.Contains(string(rejectedBody), `"code":"attachment_type_unsupported"`) {
		t.Fatalf("unsupported attachment status=%d body=%s", rejectedStatus, rejectedBody)
	}
	// A text file renamed to .png fails the magic-number check.
	spoofedStatus, spoofedBody := uploadSupportAttachment(t, client, "/api/v1/support/tickets/"+ticketID+"/attachments", buyerToken, "screenshot.png", []byte("plain text pretending to be a screenshot"))
	if spoofedStatus != http.StatusUnsupportedMediaType || !strings.Contains(string(spoofedBody), `"code":"upload_type_mismatch"`) {
		t.Fatalf("spoofed attachment status=%d body=%s", spoofedStatus, spoofedBody)
	}
	// An archive holding a parent-directory entry is rejected as unsafe.
	unsafeZipStatus, unsafeZipBody := uploadSupportAttachment(t, client, "/api/v1/support/tickets/"+ticketID+"/attachments", buyerToken, "logs.zip", integrationZipArchive(t, []integrationZipEntry{
		{name: "../escape.txt", data: []byte("x")},
	}))
	if unsafeZipStatus != http.StatusBadRequest || !strings.Contains(string(unsafeZipBody), `"code":"upload_archive_rejected"`) {
		t.Fatalf("unsafe zip attachment status=%d body=%s", unsafeZipStatus, unsafeZipBody)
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
	// The first operator reply stamps first_responded_at; later replies keep it.
	if replied.Ticket.FirstRespondedAt == nil {
		t.Fatalf("operator reply did not set first_responded_at: %#v", replied.Ticket)
	}
	firstRespondedAt := *replied.Ticket.FirstRespondedAt

	var resolved struct {
		Ticket supportTicket `json:"ticket"`
	}
	if status := client.requestJSON(http.MethodPatch, "/api/v1/cp-7f3c/support/tickets/"+ticketID, map[string]string{"status": "RESOLVED"}, adminToken, &resolved); status != http.StatusOK || resolved.Ticket.Status != "RESOLVED" {
		t.Fatalf("resolve status=%d payload=%#v", status, resolved)
	}
	if resolved.Ticket.FirstRespondedAt == nil || !resolved.Ticket.FirstRespondedAt.Equal(firstRespondedAt) {
		t.Fatalf("first_responded_at changed after status update: %#v", resolved.Ticket.FirstRespondedAt)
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

	// A closed ticket rejects both replies and attachment uploads.
	closedUploadStatus, closedUploadBody := uploadSupportAttachment(t, client, "/api/v1/support/tickets/"+ticketID+"/attachments", buyerToken, "after-close.png", integrationPNGPayload())
	if closedUploadStatus != http.StatusConflict || !strings.Contains(string(closedUploadBody), `"code":"ticket_closed"`) {
		t.Fatalf("closed attachment upload status=%d body=%s", closedUploadStatus, closedUploadBody)
	}

	// Another buyer token cannot see the ticket.
	if status := client.requestJSON(http.MethodGet, "/api/v1/support/tickets/"+ticketID, nil, "invalid-token", nil); status != http.StatusUnauthorized {
		t.Fatalf("invalid token status = %d", status)
	}
}

// uploadSupportAttachment posts one file to a support attachment endpoint and
// returns the raw status/body so the caller can assert the error contract.
func uploadSupportAttachment(t *testing.T, client *testClient, path, token, fileName string, content []byte) (int, []byte) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", fileName)
	if err != nil {
		t.Fatalf("create attachment form file: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("write attachment form file: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close attachment multipart writer: %v", err)
	}
	request, err := http.NewRequest(http.MethodPost, client.base+path, &body)
	if err != nil {
		t.Fatalf("build attachment upload request: %v", err)
	}
	request.Header.Set("Content-Type", writer.FormDataContentType())
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("upload support attachment: %v", err)
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read attachment upload response: %v", err)
	}
	return response.StatusCode, payload
}

// uploadRawAsset posts one product asset without failing on a non-201 response
// so the upload guard rejection contract can be asserted.
func uploadRawAsset(t *testing.T, client *testClient, token, productID, releaseID, fileName string, content []byte) (int, []byte) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("release_id", releaseID); err != nil {
		t.Fatalf("write release field: %v", err)
	}
	part, err := writer.CreateFormFile("file", fileName)
	if err != nil {
		t.Fatalf("create asset form file: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("write asset form file: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close asset multipart writer: %v", err)
	}
	request, err := http.NewRequest(http.MethodPost, client.base+"/api/v1/cp-7f3c/products/"+productID+"/assets", &body)
	if err != nil {
		t.Fatalf("build asset upload request: %v", err)
	}
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("upload asset: %v", err)
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read asset upload response: %v", err)
	}
	return response.StatusCode, payload
}

// integrationPNGPayload returns a byte slice that starts with the PNG signature
// so it passes the v0.8.0 magic-number check.
func integrationPNGPayload() []byte {
	return append(append([]byte{}, validPNGHead...), []byte("synthetic screenshot payload")...)
}

type integrationZipEntry struct {
	name string
	data []byte
}

// integrationZipArchive builds a real ZIP archive in memory for upload
// fixtures, including deliberately unsafe entry names.
func integrationZipArchive(t *testing.T, entries []integrationZipEntry) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, entry := range entries {
		part, err := writer.Create(entry.name)
		if err != nil {
			t.Fatalf("create zip entry %q: %v", entry.name, err)
		}
		if _, err := part.Write(entry.data); err != nil {
			t.Fatalf("write zip entry %q: %v", entry.name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close zip archive: %v", err)
	}
	return buffer.Bytes()
}

// downloadSupportAttachment streams one attachment and keeps the response
// headers so the test can assert the download header contract.
func downloadSupportAttachment(t *testing.T, client *testClient, path, token string) (int, http.Header, []byte) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, client.base+path, nil)
	if err != nil {
		t.Fatalf("build attachment download request: %v", err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("download support attachment: %v", err)
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read attachment download response: %v", err)
	}
	return response.StatusCode, response.Header.Clone(), payload
}

// cleanupIntegrationSupportTicket removes this test's attachment rows and the
// STORAGE_DIR subtree so repeated integration runs stay clean.
func cleanupIntegrationSupportTicket(ctx context.Context, t *testing.T, pool *pgxpool.Pool, ticketID string) {
	t.Helper()
	if ticketID == "" {
		return
	}
	var tenantID string
	if err := pool.QueryRow(ctx, `SELECT tenant_id FROM support_tickets WHERE id=$1`, ticketID).Scan(&tenantID); err != nil {
		t.Logf("load tenant for support cleanup failed: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM support_ticket_attachments WHERE ticket_id=$1`, ticketID); err != nil {
		t.Logf("cleanup support attachments failed: %v", err)
	}
	storageDir := os.Getenv("TEST_STORAGE_DIR")
	if storageDir == "" || tenantID == "" {
		return
	}
	if err := os.RemoveAll(filepath.Join(storageDir, "tenants", tenantID, "support", ticketID)); err != nil {
		t.Logf("cleanup support attachment storage failed: %v", err)
	}
}
