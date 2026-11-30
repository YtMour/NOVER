package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestProductInputNormalizeAndValidate(t *testing.T) {
	input := productInput{Name: "  中文商品  ", Description: "  简介  ", Detail: "  第一段\n\n第二段  "}
	input.normalize()
	if input.Name != "中文商品" || input.Description != "简介" || input.Detail != "第一段\n\n第二段" {
		t.Fatalf("normalized input = %#v", input)
	}
	if !input.valid() {
		t.Fatal("valid Unicode product input was rejected")
	}

	input.Name = strings.Repeat("商", 121)
	if input.valid() {
		t.Fatal("product name longer than 120 characters was accepted")
	}
}

func TestCreateActiveProductRequiresDeliveryAsset(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/cp-7f3c/products", bytes.NewBufferString(`{"name":"Publish too early","description":"test","detail":"","status":"ACTIVE"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()

	(&App{}).createProduct(response, request)

	if response.Code != http.StatusConflict {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusConflict, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `"code":"delivery_asset_required"`) {
		t.Fatalf("response did not contain delivery_asset_required: %s", response.Body.String())
	}
}

// catalogRequest builds a public catalog request from query parameters so the
// tests exercise the same URL parsing path as chi does in production.
func catalogRequest(values url.Values) *http.Request {
	path := "/api/v1/products"
	if encoded := values.Encode(); encoded != "" {
		path += "?" + encoded
	}
	return httptest.NewRequest(http.MethodGet, path, nil)
}

func TestParseProductFilter(t *testing.T) {
	longQuery := strings.Repeat("a", maxProductQueryRunes)
	tooLongQuery := strings.Repeat("a", maxProductQueryRunes+1)

	tests := []struct {
		name    string
		values  url.Values
		want    productFilter
		wantErr bool
	}{
		{name: "no parameters defaults to latest", values: url.Values{}, want: productFilter{Sort: productSortLatest}},
		{name: "query is trimmed and kept", values: url.Values{"q": {"  Go API  "}}, want: productFilter{Query: "Go API", Sort: productSortLatest}},
		{name: "blank query is ignored", values: url.Values{"q": {"   "}}, want: productFilter{Sort: productSortLatest}},
		{name: "query at the length limit", values: url.Values{"q": {longQuery}}, want: productFilter{Query: longQuery, Sort: productSortLatest}},
		{name: "query over the length limit", values: url.Values{"q": {tooLongQuery}}, wantErr: true},
		{name: "unicode query counts runes not bytes", values: url.Values{"q": {strings.Repeat("商", maxProductQueryRunes)}}, want: productFilter{Query: strings.Repeat("商", maxProductQueryRunes), Sort: productSortLatest}},
		{name: "unicode query over the rune limit", values: url.Values{"q": {strings.Repeat("商", maxProductQueryRunes+1)}}, wantErr: true},
		{name: "sort name", values: url.Values{"sort": {"name"}}, want: productFilter{Sort: productSortName}},
		{name: "sort latest", values: url.Values{"sort": {"latest"}}, want: productFilter{Sort: productSortLatest}},
		{name: "sort is case insensitive", values: url.Values{"sort": {" NAME "}}, want: productFilter{Sort: productSortName}},
		{name: "empty sort falls back to latest", values: url.Values{"sort": {""}}, want: productFilter{Sort: productSortLatest}},
		{name: "unknown sort is rejected", values: url.Values{"sort": {"price"}}, wantErr: true},
		{name: "update policy lifetime", values: url.Values{"update_policy": {"LIFETIME"}}, want: productFilter{Sort: productSortLatest, UpdatePolicy: "LIFETIME"}},
		{name: "update policy till date", values: url.Values{"update_policy": {"TILL_DATE"}}, want: productFilter{Sort: productSortLatest, UpdatePolicy: "TILL_DATE"}},
		{name: "update policy current only", values: url.Values{"update_policy": {"CURRENT_ONLY"}}, want: productFilter{Sort: productSortLatest, UpdatePolicy: "CURRENT_ONLY"}},
		{name: "update policy is normalized to upper case", values: url.Values{"update_policy": {"till_date"}}, want: productFilter{Sort: productSortLatest, UpdatePolicy: "TILL_DATE"}},
		{name: "empty update policy keeps every policy", values: url.Values{"update_policy": {""}}, want: productFilter{Sort: productSortLatest}},
		{name: "unknown update policy is rejected", values: url.Values{"update_policy": {"ALL"}}, wantErr: true},
		{name: "updates policy typos are rejected", values: url.Values{"update_policy": {"LIFETIMES"}}, wantErr: true},
		{
			name:   "combined filters",
			values: url.Values{"q": {" kit "}, "sort": {"name"}, "update_policy": {"CURRENT_ONLY"}},
			want:   productFilter{Query: "kit", Sort: productSortName, UpdatePolicy: "CURRENT_ONLY"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseProductFilter(catalogRequest(test.values))
			if test.wantErr {
				if err == nil {
					t.Fatalf("parseProductFilter(%v) = %#v, want error", test.values, got)
				}
				if got != (productFilter{}) {
					t.Fatalf("parseProductFilter(%v) returned %#v alongside the error", test.values, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseProductFilter(%v) returned unexpected error: %v", test.values, err)
			}
			if got != test.want {
				t.Fatalf("parseProductFilter(%v) = %#v, want %#v", test.values, got, test.want)
			}
		})
	}
}

func TestEscapeLike(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "plain text is unchanged", input: "Go API", want: "Go API"},
		{name: "empty input", input: "", want: ""},
		{name: "percent is escaped", input: "50% off", want: `50\% off`},
		{name: "underscore is escaped", input: "go_api", want: `go\_api`},
		{name: "backslash is escaped", input: `C:\dir`, want: `C:\\dir`},
		{name: "wildcards only", input: "%_", want: `\%\_`},
		{name: "backslash before wildcard", input: `100%\_`, want: `100\%\\\_`},
		{name: "backslash is not double escaped", input: `\\`, want: `\\\\`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := escapeLike(test.input); got != test.want {
				t.Fatalf("escapeLike(%q) = %q, want %q", test.input, got, test.want)
			}
		})
	}
}

func TestProductFilterOrderBy(t *testing.T) {
	if got := (productFilter{Sort: productSortName}).orderByClause(); got != "p.name ASC, p.created_at DESC" {
		t.Fatalf("name order = %q", got)
	}
	latest := (productFilter{Sort: productSortLatest}).orderByClause()
	for _, fragment := range []string{productPublishedAtSQL, "DESC NULLS LAST", "p.created_at DESC"} {
		if !strings.Contains(latest, fragment) {
			t.Fatalf("latest order %q is missing %q", latest, fragment)
		}
	}
	// An unset Sort must behave like latest rather than dropping the ORDER BY.
	if zero := (productFilter{}).orderByClause(); zero != latest {
		t.Fatalf("zero-value order = %q, want %q", zero, latest)
	}
}

func TestPublicProductsSQLKeepsFiltersParameterized(t *testing.T) {
	noFilterSQL, noFilterArgs := publicProductsSQL("tenant-default", productFilter{Sort: productSortLatest})
	if len(noFilterArgs) != 1 || noFilterArgs[0] != "tenant-default" {
		t.Fatalf("unfiltered args = %#v", noFilterArgs)
	}
	if !strings.Contains(noFilterSQL, "p.tenant_id=$1 AND p.status='ACTIVE'") {
		t.Fatalf("unfiltered SQL lost tenant/ACTIVE scoping: %s", noFilterSQL)
	}
	if strings.Contains(noFilterSQL, "ILIKE") {
		t.Fatalf("unfiltered SQL should not search: %s", noFilterSQL)
	}

	injection := `50%_' OR 1=1--`
	filteredSQL, filteredArgs := publicProductsSQL("tenant-a", productFilter{Query: injection, Sort: productSortName, UpdatePolicy: "TILL_DATE"})
	if len(filteredArgs) != 3 {
		t.Fatalf("filtered args = %#v", filteredArgs)
	}
	if filteredArgs[0] != "tenant-a" || filteredArgs[2] != "TILL_DATE" {
		t.Fatalf("filtered args out of order: %#v", filteredArgs)
	}
	pattern, ok := filteredArgs[1].(string)
	if !ok {
		t.Fatalf("q argument is %T, want string", filteredArgs[1])
	}
	if pattern != "%"+escapeLike(injection)+"%" {
		t.Fatalf("q pattern = %q", pattern)
	}
	if strings.Contains(filteredSQL, "1=1") || strings.Contains(filteredSQL, injection) {
		t.Fatalf("raw q leaked into SQL: %s", filteredSQL)
	}
	if !strings.Contains(filteredSQL, "p.name ILIKE $2 ESCAPE '\\' OR p.description ILIKE $2 ESCAPE '\\'") {
		t.Fatalf("ELIKE clause is not parameterized on $2: %s", filteredSQL)
	}
	if !strings.Contains(filteredSQL, "p.update_policy=$3") {
		t.Fatalf("update policy clause is not parameterized on $3: %s", filteredSQL)
	}
	if !strings.HasSuffix(filteredSQL, "ORDER BY p.name ASC, p.created_at DESC") {
		t.Fatalf("name sort order missing: %s", filteredSQL)
	}
	t.Logf("filtered catalog SQL: %s", filteredSQL)
}

func TestPublicProductListRejectsInvalidFilter(t *testing.T) {
	tests := []struct {
		name   string
		values url.Values
	}{
		{name: "unknown sort", values: url.Values{"sort": {"popular"}}},
		{name: "unknown update policy", values: url.Values{"update_policy": {"FOREVER"}}},
		{name: "query too long", values: url.Values{"q": {strings.Repeat("x", maxProductQueryRunes+1)}}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			// Validation runs before the database is touched, so a bare App is enough.
			(&App{}).writePublicProducts(response, catalogRequest(test.values), defaultTenantID, "", "")

			if response.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusBadRequest, response.Body.String())
			}
			if !strings.Contains(response.Body.String(), `"code":"invalid_product_filter"`) {
				t.Fatalf("response did not contain invalid_product_filter: %s", response.Body.String())
			}
		})
	}
}
