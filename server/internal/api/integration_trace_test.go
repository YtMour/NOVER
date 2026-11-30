//go:build integration

// Download traceability coverage: ticket marker, buyer history, operator trace
// query, and the delivery `updates` list. Runs against a disposable PostgreSQL
// database:
//
//	TEST_DATABASE_URL=postgres://... go test -tags=integration ./internal/api
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// traceOperatorAPI matches the operator API path configured by
// newIntegrationServer (cfg.OperatorAPIPath).
const traceOperatorAPI = "cp-7f3c"

func TestIntegrationDownloadTraceability(t *testing.T) {
	_, pool, client := newIntegrationServer(t)
	ctx := context.Background()
	suffix := time.Now().UnixNano()

	login := client.login("admin", "admin")
	if login.MFARequired {
		t.Fatal("integration database admin unexpectedly requires MFA; use a disposable database")
	}
	adminToken := login.AccessToken

	// --- lifetime product: trace marker + update visibility -----------------
	productID := traceCreateProduct(t, client, adminToken, fmt.Sprintf("Trace product %d", suffix), "LIFETIME")
	t.Cleanup(func() { cleanupIntegrationProduct(ctx, t, pool, productID) })
	releaseOne := traceCreateRelease(t, client, adminToken, productID, "1.0.0", "initial trace release")
	fileContent := []byte("trace delivery payload " + fmt.Sprint(suffix))
	assetID := uploadIntegrationAsset(t, client, adminToken, productID, releaseOne, "trace.txt", fileContent)
	tracePublishProduct(t, client, adminToken, productID)
	tracePublishRelease(t, client, adminToken, productID, releaseOne)

	buyerToken := traceIssueAndRedeem(t, client, adminToken, productID, releaseOne, 5)

	status, payload := client.request(http.MethodGet, "/api/v1/delivery", nil, buyerToken)
	if status != http.StatusOK {
		t.Fatalf("delivery status = %d body=%s", status, payload)
	}
	if !bytes.Contains(payload, []byte(`"updates":[]`)) {
		t.Fatalf("delivery response must always include an empty updates array: %s", payload)
	}
	var delivery struct {
		EntitlementID string `json:"entitlement_id"`
		BaseVersion   string `json:"base_version"`
		Assets        []struct {
			ID string `json:"id"`
		} `json:"assets"`
		Updates []struct {
			ReleaseID string `json:"release_id"`
			Version   string `json:"version"`
		} `json:"updates"`
	}
	if err := json.Unmarshal(payload, &delivery); err != nil {
		t.Fatalf("decode delivery: %v", err)
	}
	if delivery.BaseVersion != "1.0.0" || delivery.EntitlementID == "" {
		t.Fatalf("delivery payload = %#v", delivery)
	}

	var ticket struct {
		URL    string `json:"url"`
		Marker string `json:"marker"`
	}
	status = client.requestJSON(http.MethodPost, "/api/v1/assets/"+assetID+"/ticket", nil, buyerToken, &ticket)
	if status != http.StatusCreated || ticket.URL == "" {
		t.Fatalf("ticket status=%d url=%q", status, ticket.URL)
	}
	if !strings.HasPrefix(ticket.Marker, downloadMarkerPrefix) || len(ticket.Marker) != 2+downloadMarkerHexLen {
		t.Fatalf("ticket marker = %q, want %s + %d hex characters", ticket.Marker, downloadMarkerPrefix, downloadMarkerHexLen)
	}

	downloadRequest, err := http.NewRequest(http.MethodGet, client.base+ticket.URL, nil)
	if err != nil {
		t.Fatalf("build download request: %v", err)
	}
	downloadResponse, err := http.DefaultClient.Do(downloadRequest)
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	downloaded, _ := io.ReadAll(downloadResponse.Body)
	downloadResponse.Body.Close()
	if downloadResponse.StatusCode != http.StatusOK || !bytes.Equal(downloaded, fileContent) {
		t.Fatalf("download status=%d bytes=%d", downloadResponse.StatusCode, len(downloaded))
	}
	if got := downloadResponse.Header.Get("X-Download-Marker"); got != ticket.Marker {
		t.Fatalf("X-Download-Marker = %q, want %q", got, ticket.Marker)
	}

	// --- buyer history shows the same marker --------------------------------
	var history struct {
		Items []struct {
			ID             string `json:"id"`
			Marker         string `json:"marker"`
			FileName       string `json:"file_name"`
			ReleaseVersion string `json:"release_version"`
			Result         string `json:"result"`
			CreatedAt      string `json:"created_at"`
		} `json:"items"`
		Total int `json:"total"`
	}
	status = client.requestJSON(http.MethodGet, "/api/v1/delivery/downloads?limit=20", nil, buyerToken, &history)
	if status != http.StatusOK {
		t.Fatalf("buyer download history status = %d", status)
	}
	if history.Total < 1 || len(history.Items) < 1 {
		t.Fatalf("buyer history empty: total=%d items=%d", history.Total, len(history.Items))
	}
	latest := history.Items[0]
	if latest.Marker != ticket.Marker || latest.FileName != "trace.txt" || latest.ReleaseVersion != "1.0.0" || latest.Result != "STARTED" || latest.CreatedAt == "" {
		t.Fatalf("buyer history item = %#v", latest)
	}
	if status, _ := client.request(http.MethodGet, "/api/v1/delivery/downloads?limit=51", nil, buyerToken); status != http.StatusBadRequest {
		t.Fatalf("buyer history limit=51 status = %d, want 400", status)
	}

	// --- operator trace query by marker and entitlement ---------------------
	var traced struct {
		Items []struct {
			Marker        string `json:"marker"`
			EntitlementID string `json:"entitlement_id"`
			FileName      string `json:"file_name"`
			Result        string `json:"result"`
			RequestID     string `json:"request_id"`
		} `json:"items"`
		Total   int  `json:"total"`
		Limit   int  `json:"limit"`
		Offset  int  `json:"offset"`
		HasMore bool `json:"has_more"`
	}
	status = client.requestJSON(http.MethodGet, "/api/v1/"+traceOperatorAPI+"/downloads?marker="+ticket.Marker, nil, adminToken, &traced)
	if status != http.StatusOK {
		t.Fatalf("operator trace status = %d", status)
	}
	if traced.Total != 1 || len(traced.Items) != 1 {
		t.Fatalf("operator trace total=%d items=%d", traced.Total, len(traced.Items))
	}
	if traced.Items[0].Marker != ticket.Marker || traced.Items[0].EntitlementID != delivery.EntitlementID || traced.Items[0].FileName != "trace.txt" || traced.Items[0].Result != "STARTED" {
		t.Fatalf("operator trace item = %#v", traced.Items[0])
	}
	if traced.Items[0].RequestID == "" {
		t.Fatal("operator trace item is missing the request id")
	}
	if traced.Limit != 50 || traced.Offset != 0 || traced.HasMore {
		t.Fatalf("operator pagination = limit %d offset %d has_more %v", traced.Limit, traced.Offset, traced.HasMore)
	}

	status = client.requestJSON(http.MethodGet, "/api/v1/"+traceOperatorAPI+"/downloads?entitlement_id="+delivery.EntitlementID, nil, adminToken, &traced)
	if status != http.StatusOK || traced.Total < 1 {
		t.Fatalf("operator entitlement filter status=%d total=%d", status, traced.Total)
	}
	status = client.requestJSON(http.MethodGet, "/api/v1/"+traceOperatorAPI+"/downloads?marker=NVffffffffffffffffffff", nil, adminToken, &traced)
	if status != http.StatusOK || traced.Total != 0 || len(traced.Items) != 0 {
		t.Fatalf("unknown marker status=%d total=%d", status, traced.Total)
	}
	if status, _ := client.request(http.MethodGet, "/api/v1/"+traceOperatorAPI+"/downloads", nil, ""); status != http.StatusUnauthorized {
		t.Fatalf("operator trace without session status = %d, want 401", status)
	}

	// --- a new published release appears in updates -------------------------
	releaseTwo := traceCreateRelease(t, client, adminToken, productID, "1.1.0", "trace update")
	uploadIntegrationAsset(t, client, adminToken, productID, releaseTwo, "trace-2.txt", []byte("trace update payload"))
	tracePublishRelease(t, client, adminToken, productID, releaseTwo)

	status = client.requestJSON(http.MethodGet, "/api/v1/delivery", nil, buyerToken, &delivery)
	if status != http.StatusOK {
		t.Fatalf("delivery after update status = %d", status)
	}
	if len(delivery.Updates) != 1 || delivery.Updates[0].ReleaseID != releaseTwo || delivery.Updates[0].Version != "1.1.0" {
		t.Fatalf("delivery updates = %#v, want release %s (1.1.0)", delivery.Updates, releaseTwo)
	}

	// --- CURRENT_ONLY never advertises newer releases -----------------------
	currentProductID := traceCreateProduct(t, client, adminToken, fmt.Sprintf("Trace current-only %d", suffix), "CURRENT_ONLY")
	t.Cleanup(func() { cleanupIntegrationProduct(ctx, t, pool, currentProductID) })
	currentRelease := traceCreateRelease(t, client, adminToken, currentProductID, "1.0.0", "current only base")
	uploadIntegrationAsset(t, client, adminToken, currentProductID, currentRelease, "current.txt", []byte("current only payload"))
	tracePublishProduct(t, client, adminToken, currentProductID)
	tracePublishRelease(t, client, adminToken, currentProductID, currentRelease)

	currentBuyer := traceIssueAndRedeem(t, client, adminToken, currentProductID, currentRelease, 3)

	newerRelease := traceCreateRelease(t, client, adminToken, currentProductID, "2.0.0", "must stay hidden")
	uploadIntegrationAsset(t, client, adminToken, currentProductID, newerRelease, "current-2.txt", []byte("newer payload"))
	tracePublishRelease(t, client, adminToken, currentProductID, newerRelease)

	status, payload = client.request(http.MethodGet, "/api/v1/delivery", nil, currentBuyer)
	if status != http.StatusOK {
		t.Fatalf("current-only delivery status = %d", status)
	}
	if !bytes.Contains(payload, []byte(`"updates":[]`)) {
		t.Fatalf("CURRENT_ONLY must not advertise updates: %s", payload)
	}
}

func traceCreateProduct(t *testing.T, client *testClient, token, name, updatePolicy string) string {
	t.Helper()
	var product struct {
		ID string `json:"id"`
	}
	status := client.requestJSON(http.MethodPost, "/api/v1/"+traceOperatorAPI+"/products", map[string]any{
		"name":           name,
		"description":    "integration trace product",
		"detail":         "integration trace detail",
		"highlights":     []string{"trace"},
		"license_terms":  "integration license",
		"requirements":   "Go and Postgres",
		"support_period": "30 days",
		"update_policy":  updatePolicy,
		"update_until":   nil,
		"status":         "DRAFT",
	}, token, &product)
	if status != http.StatusCreated || product.ID == "" {
		t.Fatalf("create trace product status=%d body=%#v", status, product)
	}
	return product.ID
}

func traceCreateRelease(t *testing.T, client *testClient, token, productID, version, changelog string) string {
	t.Helper()
	var release struct {
		ID string `json:"id"`
	}
	status := client.requestJSON(http.MethodPost, "/api/v1/"+traceOperatorAPI+"/products/"+productID+"/releases", map[string]string{"version": version, "changelog": changelog}, token, &release)
	if status != http.StatusCreated || release.ID == "" {
		t.Fatalf("create trace release %s status=%d", version, status)
	}
	return release.ID
}

func tracePublishProduct(t *testing.T, client *testClient, token, productID string) {
	t.Helper()
	if status := client.requestJSON(http.MethodPost, "/api/v1/"+traceOperatorAPI+"/products/"+productID+"/status", map[string]string{"status": "ACTIVE"}, token, nil); status != http.StatusOK {
		t.Fatalf("publish trace product status=%d", status)
	}
}

func tracePublishRelease(t *testing.T, client *testClient, token, productID, releaseID string) {
	t.Helper()
	if status := client.requestJSON(http.MethodPost, "/api/v1/"+traceOperatorAPI+"/products/"+productID+"/releases/"+releaseID+"/status", map[string]string{"status": "PUBLISHED"}, token, nil); status != http.StatusOK {
		t.Fatalf("publish trace release status=%d", status)
	}
}

func traceIssueAndRedeem(t *testing.T, client *testClient, token, productID, releaseID string, maxDownloads int) string {
	t.Helper()
	var issued struct {
		Codes []string `json:"codes"`
	}
	status := client.requestJSON(http.MethodPost, "/api/v1/"+traceOperatorAPI+"/products/"+productID+"/codes", map[string]any{
		"count": 1, "code_ttl_days": 7, "access_days": 30, "max_downloads": maxDownloads, "release_id": releaseID,
	}, token, &issued)
	if status != http.StatusCreated || len(issued.Codes) != 1 {
		t.Fatalf("issue trace codes status=%d body=%#v", status, issued)
	}
	var redeemed struct {
		AccessToken string `json:"access_token"`
	}
	status = client.requestJSON(http.MethodPost, "/api/v1/redeem", map[string]string{"code": issued.Codes[0]}, "", &redeemed)
	if status != http.StatusCreated || redeemed.AccessToken == "" {
		t.Fatalf("redeem trace code status=%d", status)
	}
	return redeemed.AccessToken
}
