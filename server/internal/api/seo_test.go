package api

import (
	"encoding/json"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// The SEO endpoints are shaped by pure functions so the contract (budgets,
// canonical paths, JSON-LD, XML validity) can be checked without a database.

func TestSeoTruncate(t *testing.T) {
	tests := []struct {
		name string
		text string
		max  int
		want string
	}{
		{name: "empty stays empty", text: "", max: seoTitleMaxRunes, want: ""},
		{name: "short text is unchanged", text: "Starter Kit", max: seoTitleMaxRunes, want: "Starter Kit"},
		{name: "text at the budget is unchanged", text: strings.Repeat("a", seoTitleMaxRunes), max: seoTitleMaxRunes, want: strings.Repeat("a", seoTitleMaxRunes)},
		{name: "one over the budget is truncated with an ellipsis", text: strings.Repeat("a", seoTitleMaxRunes+1), max: seoTitleMaxRunes, want: strings.Repeat("a", seoTitleMaxRunes-1) + seoEllipsis},
		{name: "newlines collapse", text: "first line\n\nsecond line", max: seoTitleMaxRunes, want: "first line second line"},
		{name: "repeated spaces collapse", text: "  a   b  ", max: seoTitleMaxRunes, want: "a b"},
		{name: "cjk counts runes not bytes", text: strings.Repeat("商", seoTitleMaxRunes), max: seoTitleMaxRunes, want: strings.Repeat("商", seoTitleMaxRunes)},
		{name: "cjk truncation stays on a rune boundary", text: strings.Repeat("商", seoTitleMaxRunes+5), max: seoTitleMaxRunes, want: strings.Repeat("商", seoTitleMaxRunes-1) + seoEllipsis},
		{name: "maximum of one returns just the ellipsis", text: "abc", max: 1, want: seoEllipsis},
		{name: "non-positive budget returns empty", text: "abc", max: 0, want: ""},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := seoTruncate(test.text, test.max)
			if got != test.want {
				t.Fatalf("seoTruncate(%q, %d) = %q, want %q", test.text, test.max, got, test.want)
			}
			if test.max > 0 && utf8.RuneCountInString(got) > test.max {
				t.Fatalf("seoTruncate(%q, %d) = %q has %d runes", test.text, test.max, got, utf8.RuneCountInString(got))
			}
		})
	}
}

func TestSeoPlainText(t *testing.T) {
	tests := []struct {
		name     string
		markdown string
		want     string
	}{
		{name: "plain text passes through", markdown: "一次购买，永久可下载。", want: "一次购买，永久可下载。"},
		{name: "headings lose their marker", markdown: "## 亮点\n内容", want: "亮点 内容"},
		{name: "list markers are dropped", markdown: "- 第一条\n- 第二条", want: "第一条 第二条"},
		{name: "ordered list markers are dropped", markdown: "1. 第一条\n2) 第二条", want: "第一条 第二条"},
		{name: "links keep their label", markdown: "见[文档](https://example.test/a)", want: "见文档"},
		{name: "images keep their alt text", markdown: "![封面](https://example.test/a.png)", want: "封面"},
		{name: "inline code loses the backticks", markdown: "运行 `npm test`, 没有 \"快速\"", want: "运行 npm test, 没有 \"快速\""},
		{name: "code fences disappear", markdown: "前\n```go\nfmt.Println(1)\n```\n后", want: "前 后"},
		{name: "quotes lose the marker", markdown: "> 引用一段", want: "引用一段"},
		{name: "emphasis markers are dropped", markdown: "**重点** 与 _斜体_", want: "重点 与 斜体"},
		{name: "html tags are dropped", markdown: "说明 <b>加粗</b> 结尾", want: "说明 加粗 结尾"},
		{name: "empty markdown stays empty", markdown: "   \n\n ", want: ""},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := seoPlainText(test.markdown); got != test.want {
				t.Fatalf("seoPlainText(%q) = %q, want %q", test.markdown, got, test.want)
			}
		})
	}
}

func TestSeoProductTitle(t *testing.T) {
	tests := []struct {
		name  string
		name0 string
		want  string
	}{
		{name: "brand suffix is appended", name0: "Starter Kit", want: "Starter Kit · 知屿 NOVER"},
		{name: "name is trimmed", name0: "  Starter Kit  ", want: "Starter Kit · 知屿 NOVER"},
		{name: "empty product name falls back", name0: "  ", want: "商品详情 · 知屿 NOVER"},
		{name: "long name is truncated", name0: strings.Repeat("商", 90), want: strings.Repeat("商", seoTitleMaxRunes-1) + seoEllipsis},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := seoProductTitle(test.name0)
			if utf8.RuneCountInString(got) > seoTitleMaxRunes {
				t.Fatalf("title %q is %d runes, budget is %d", got, utf8.RuneCountInString(got), seoTitleMaxRunes)
			}
			if got != test.want {
				t.Fatalf("seoProductTitle(%q) = %q, want %q", test.name0, got, test.want)
			}
		})
	}
}

func TestSeoProductDescription(t *testing.T) {
	longDescription := strings.Repeat("描", 200)
	got := seoProductDescription(longDescription, "")
	if utf8.RuneCountInString(got) > seoDescriptionMaxRunes {
		t.Fatalf("description is %d runes, budget is %d", utf8.RuneCountInString(got), seoDescriptionMaxRunes)
	}
	if !strings.HasSuffix(got, seoEllipsis) {
		t.Fatalf("truncated description %q does not end with the ellipsis", got)
	}

	if got := seoProductDescription("  短简介  ", "## 详情\n正文"); got != "短简介" {
		t.Fatalf("description should prefer the short description, got %q", got)
	}
	if got := seoProductDescription("", "## 详情\n第一段正文"); got != "详情 第一段正文" {
		t.Fatalf("description should fall back to the detail prose, got %q", got)
	}
	if got := seoProductDescription("  ", "\n\n"); got != "" {
		t.Fatalf("empty description and detail should yield no text, got %q", got)
	}

	fallback := seoDescriptionFallback("Starter Kit")
	if !strings.Contains(fallback, "Starter Kit") || utf8.RuneCountInString(fallback) > seoDescriptionMaxRunes {
		t.Fatalf("fallback description = %q", fallback)
	}
}

func TestSeoCanonicalAndImagePaths(t *testing.T) {
	if got := seoProductCanonicalPath("p1", ""); got != "/products/p1" {
		t.Fatalf("default canonical path = %q", got)
	}
	if got := seoProductCanonicalPath("p1", "acme"); got != "/spaces/acme/products/p1" {
		t.Fatalf("space canonical path = %q", got)
	}
	if got := seoSpaceCanonicalPath("acme"); got != "/spaces/acme" {
		t.Fatalf("space path = %q", got)
	}
	if got := seoImagePath("p1", "i1", ""); got != "/api/v1/products/p1/images/i1" {
		t.Fatalf("default image path = %q", got)
	}
	if got := seoImagePath("p1", "i1", "acme"); got != "/api/v1/spaces/acme/products/p1/images/i1" {
		t.Fatalf("space image path = %q", got)
	}
	if got := seoImagePath("", "i1", ""); got != "" {
		t.Fatalf("incomplete image path = %q, want empty", got)
	}
	if got := seoURL("https://shop.example.com/", "/products/p1"); got != "https://shop.example.com/products/p1" {
		t.Fatalf("seoURL = %q", got)
	}
	if got := seoURL("https://shop.example.com/nover", "/"); got != "https://shop.example.com/nover/" {
		t.Fatalf("seoURL with prefix = %q", got)
	}
}

func TestSeoPathParam(t *testing.T) {
	tests := []struct {
		name  string
		value string
		ok    bool
		want  string
	}{
		{name: "uuid is accepted", value: "0f8fad5b-d9cb-469f-a165-70867728950e", ok: true, want: "0f8fad5b-d9cb-469f-a165-70867728950e"},
		{name: "slug is accepted", value: "acme-store", ok: true, want: "acme-store"},
		{name: "surrounding space is trimmed", value: "  acme  ", ok: true, want: "acme"},
		{name: "underscore and dot are accepted", value: "a_1.b", ok: true, want: "a_1.b"},
		{name: "empty is rejected", value: "", ok: false},
		{name: "blank is rejected", value: "   ", ok: false},
		{name: "too long is rejected", value: strings.Repeat("a", seoMaxPathParamRunes+1), ok: false},
		{name: "slash is rejected", value: "a/b", ok: false},
		{name: "traversal is rejected", value: "..", ok: false},
		{name: "special characters are rejected", value: "p1$", ok: false},
		{name: "sql punctuation is rejected", value: "p'1", ok: false},
		{name: "cjk is rejected", value: "商品", ok: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, ok := seoPathParam(test.value, seoMaxPathParamRunes)
			if ok != test.ok {
				t.Fatalf("seoPathParam(%q) ok = %v, want %v", test.value, ok, test.ok)
			}
			if ok && got != test.want {
				t.Fatalf("seoPathParam(%q) = %q, want %q", test.value, got, test.want)
			}
			if !ok && got != "" {
				t.Fatalf("seoPathParam(%q) returned %q alongside a rejection", test.value, got)
			}
		})
	}
}

func TestSeoBaseURL(t *testing.T) {
	tests := []struct {
		name         string
		env          string
		requestURL   string
		forwardedFor string
		want         string
	}{
		{name: "https is the default scheme", requestURL: "http://shop.example.com/robots.txt", want: "https://shop.example.com"},
		{name: "x-forwarded-proto http wins for local development", requestURL: "http://shop.example.com/robots.txt", forwardedFor: "http", want: "http://shop.example.com"},
		{name: "x-forwarded-proto https is kept", requestURL: "http://shop.example.com/robots.txt", forwardedFor: "https", want: "https://shop.example.com"},
		{name: "the left-most forwarded value wins", requestURL: "http://shop.example.com/robots.txt", forwardedFor: "https, http", want: "https://shop.example.com"},
		{name: "an unknown forwarded value falls back to https", requestURL: "http://shop.example.com/robots.txt", forwardedFor: "gopher", want: "https://shop.example.com"},
		{name: "port is preserved", requestURL: "http://127.0.0.1:48080/robots.txt", forwardedFor: "http", want: "http://127.0.0.1:48080"},
		{name: "public base url wins over the request", env: "https://shop.example.com/", requestURL: "http://internal:48080/robots.txt", want: "https://shop.example.com"},
		{name: "public base url keeps its path prefix", env: "https://shop.example.com/nover/", requestURL: "http://internal:48080/robots.txt", want: "https://shop.example.com/nover"},
		{name: "local http override is allowed", env: "http://localhost:45173", requestURL: "http://internal:48080/robots.txt", want: "http://localhost:45173"},
		{name: "a non-http base url is ignored", env: "ftp://shop.example.com", requestURL: "http://shop.example.com/robots.txt", want: "https://shop.example.com"},
		{name: "a base url with a query is ignored", env: "https://shop.example.com/?x=1", requestURL: "http://shop.example.com/robots.txt", want: "https://shop.example.com"},
		{name: "a bare host is kept", requestURL: "http://evil/robots.txt", forwardedFor: "http", want: "http://evil"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv(seoPublicBaseURLEnv, test.env)
			request := httptest.NewRequest(http.MethodGet, test.requestURL, nil)
			if test.forwardedFor != "" {
				request.Header.Set("X-Forwarded-Proto", test.forwardedFor)
			}
			if got := seoBaseURL(request); got != test.want {
				t.Fatalf("seoBaseURL = %q, want %q", got, test.want)
			}
		})
	}
}

func TestSeoBaseURLRejectsHostileHost(t *testing.T) {
	t.Setenv(seoPublicBaseURLEnv, "")
	request := httptest.NewRequest(http.MethodGet, "http://shop.example.com/robots.txt", nil)
	// A Host header cannot be set through the URL, so overwrite it directly: this
	// is the only way something like "evil<script>" reaches the endpoint.
	request.Host = "evil<script>"
	if got := seoBaseURL(request); got != "https://localhost" {
		t.Fatalf("seoBaseURL with a hostile Host = %q, want https://localhost", got)
	}
}

func TestSanitizeSeoHost(t *testing.T) {
	tests := []struct {
		name string
		host string
		want string
	}{
		{name: "host is kept", host: "shop.example.com", want: "shop.example.com"},
		{name: "port is kept", host: "127.0.0.1:48080", want: "127.0.0.1:48080"},
		{name: "ipv6 literal is kept", host: "[::1]:48080", want: "[::1]:48080"},
		{name: "markup is rejected", host: "shop.example.com\"><script>", want: ""},
		{name: "path is rejected", host: "shop.example.com/x", want: ""},
		{name: "empty is rejected", host: "", want: ""},
		{name: "over-long host is rejected", host: strings.Repeat("a", seoMaxHostLength+1), want: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := sanitizeSeoHost(test.host); got != test.want {
				t.Fatalf("sanitizeSeoHost(%q) = %q, want %q", test.host, got, test.want)
			}
		})
	}
}

// seoJSONGraph returns the @graph nodes of one @type so tests can address them
// by name instead of by index.
func seoJSONGraph(t *testing.T, payload seoStructuredData, nodeType string) map[string]any {
	t.Helper()
	for _, node := range payload.Graph {
		if node["@type"] == nodeType {
			return node
		}
	}
	t.Fatalf("JSON-LD graph has no %q node: %#v", nodeType, payload.Graph)
	return nil
}

func TestBuildProductSEOForDefaultTenant(t *testing.T) {
	payload := buildProductSEO(seoProductPageInput{
		ProductID:   "p1",
		Name:        "Starter Kit",
		Description: "一个可直接上手的起步包。",
		Detail:      "## 详情\n不会用到这里",
		Images:      []seoImageRef{{ID: "i1"}, {ID: "i2"}},
		Base:        "https://shop.example.com",
	})

	if payload.Title != "Starter Kit · 知屿 NOVER" {
		t.Fatalf("title = %q", payload.Title)
	}
	if payload.Description != "一个可直接上手的起步包。" {
		t.Fatalf("description = %q", payload.Description)
	}
	if payload.Canonical != "https://shop.example.com/products/p1" {
		t.Fatalf("canonical = %q", payload.Canonical)
	}
	if payload.OGImage != "https://shop.example.com/api/v1/products/p1/images/i1" {
		t.Fatalf("og_image = %q", payload.OGImage)
	}

	if payload.JSONLD.Context != seoSchemaContext {
		t.Fatalf("json_ld @context = %q", payload.JSONLD.Context)
	}
	product := seoJSONGraph(t, payload.JSONLD, "Product")
	if product["name"] != "Starter Kit" || product["sku"] != "p1" {
		t.Fatalf("product node = %#v", product)
	}
	images, ok := product["image"].([]string)
	if !ok || len(images) != 2 {
		t.Fatalf("product image[] = %#v", product["image"])
	}
	if images[0] != "https://shop.example.com/api/v1/products/p1/images/i1" {
		t.Fatalf("product image[0] = %q", images[0])
	}

	offers, ok := product["offers"].(map[string]any)
	if !ok {
		t.Fatalf("product offers = %#v", product["offers"])
	}
	if offers["availability"] != "https://schema.org/InStock" {
		t.Fatalf("offers availability = %#v", offers["availability"])
	}
	// NOVER has no in-site price, so structured markup must not invent one.
	for _, key := range []string{"price", "priceCurrency", "lowPrice", "highPrice"} {
		if _, present := offers[key]; present {
			t.Fatalf("offers must not carry %q: %#v", key, offers)
		}
	}

	breadcrumb := seoJSONGraph(t, payload.JSONLD, "BreadcrumbList")
	items, ok := breadcrumb["itemListElement"].([]map[string]any)
	if !ok {
		t.Fatalf("breadcrumb items = %#v", breadcrumb["itemListElement"])
	}
	if len(items) != 2 {
		t.Fatalf("default tenant breadcrumb has %d levels, want 2", len(items))
	}
	if items[1]["position"] != 2 || items[1]["item"] != payload.Canonical {
		t.Fatalf("breadcrumb tail = %#v", items[1])
	}
}

func TestBuildProductSEOForMerchantSpace(t *testing.T) {
	payload := buildProductSEO(seoProductPageInput{
		ProductID:   "p9",
		Name:        "Bundle",
		Description: "",
		Detail:      "## 亮点\n- 十年授权\n- 内含两份素材",
		Images:      []seoImageRef{{ID: "i7"}},
		SpaceSlug:   "acme",
		SpaceLabel:  "Acme 商店",
		Base:        "https://shop.example.com/",
	})

	if payload.Canonical != "https://shop.example.com/spaces/acme/products/p9" {
		t.Fatalf("canonical = %q", payload.Canonical)
	}
	if payload.OGImage != "https://shop.example.com/api/v1/spaces/acme/products/p9/images/i7" {
		t.Fatalf("og_image = %q", payload.OGImage)
	}
	if payload.Title != "Bundle · 知屿 NOVER" {
		t.Fatalf("title = %q", payload.Title)
	}
	if payload.Description != "亮点 十年授权 内含两份素材" {
		t.Fatalf("description fallback = %q", payload.Description)
	}

	offers := seoJSONGraph(t, payload.JSONLD, "Product")["offers"].(map[string]any)
	seller := offers["seller"].(map[string]any)
	if seller["name"] != "Acme 商店" {
		t.Fatalf("seller = %#v", seller)
	}

	breadcrumb := seoJSONGraph(t, payload.JSONLD, "BreadcrumbList")
	items := breadcrumb["itemListElement"].([]map[string]any)
	if len(items) != 3 {
		t.Fatalf("space breadcrumb has %d levels, want 3", len(items))
	}
	if items[1]["item"] != "https://shop.example.com/spaces/acme" {
		t.Fatalf("space breadcrumb = %#v", items[1])
	}
	if items[2]["name"] != "Bundle" || items[2]["item"] != payload.Canonical {
		t.Fatalf("product breadcrumb = %#v", items[2])
	}
	if items[0]["position"] != 1 || items[1]["position"] != 2 || items[2]["position"] != 3 {
		t.Fatalf("breadcrumb positions = %#v", items)
	}
}

func TestBuildProductSEOEnforcesBudgets(t *testing.T) {
	payload := buildProductSEO(seoProductPageInput{
		ProductID:   "p1",
		Name:        strings.Repeat("商", 200),
		Description: strings.Repeat("述", 400),
		Base:        "https://shop.example.com",
	})
	if utf8.RuneCountInString(payload.Title) > seoTitleMaxRunes {
		t.Fatalf("title is %d runes", utf8.RuneCountInString(payload.Title))
	}
	if utf8.RuneCountInString(payload.Description) > seoDescriptionMaxRunes {
		t.Fatalf("description is %d runes", utf8.RuneCountInString(payload.Description))
	}
	if !strings.HasSuffix(payload.Title, seoEllipsis) || !strings.HasSuffix(payload.Description, seoEllipsis) {
		t.Fatalf("long title/description are not marked as truncated: %q / %q", payload.Title, payload.Description)
	}
	// No screenshots: og_image is empty but the field and image[] still exist.
	if payload.OGImage != "" {
		t.Fatalf("og_image = %q, want empty", payload.OGImage)
	}
	images, ok := seoJSONGraph(t, payload.JSONLD, "Product")["image"].([]string)
	if !ok || len(images) != 0 {
		t.Fatalf("image[] = %#v, want an empty slice", images)
	}
}

func TestSeoNewestLastMod(t *testing.T) {
	older := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	newer := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	grouped := map[string][]seoSitemapProduct{
		defaultTenantID: {{ID: "p1", LastMod: older}},
		"tenant-b":      {{ID: "p2"}, {ID: "p3", LastMod: newer}},
	}
	if got := seoNewestLastMod(grouped); !got.Equal(newer) {
		t.Fatalf("seoNewestLastMod = %v, want %v", got, newer)
	}
	if got := seoNewestLastMod(nil); !got.IsZero() {
		t.Fatalf("seoNewestLastMod(nil) = %v, want the zero time", got)
	}
	if got := seoNewestLastMod(map[string][]seoSitemapProduct{"tenant-c": {{ID: "p4"}}}); !got.IsZero() {
		t.Fatalf("seoNewestLastMod without timestamps = %v, want the zero time", got)
	}
}

func TestBuildSiteSEO(t *testing.T) {
	payload := buildSiteSEO("https://shop.example.com/", "https://shop.example.com/api/v1/products/p1/images/i1")
	if payload.Title != "知屿 NOVER · 数字交付空间" {
		t.Fatalf("title = %q", payload.Title)
	}
	if payload.Description != seoSiteDescription {
		t.Fatalf("description = %q", payload.Description)
	}
	if utf8.RuneCountInString(payload.Description) > seoDescriptionMaxRunes {
		t.Fatalf("site description is %d runes", utf8.RuneCountInString(payload.Description))
	}
	if utf8.RuneCountInString(payload.Title) > seoTitleMaxRunes {
		t.Fatalf("site title is %d runes", utf8.RuneCountInString(payload.Title))
	}
	if payload.Canonical != "https://shop.example.com/" {
		t.Fatalf("canonical = %q", payload.Canonical)
	}
	if payload.OGImage == "" {
		t.Fatal("og_image should be the supplied screenshot")
	}
	if empty := buildSiteSEO("https://shop.example.com", ""); empty.OGImage != "" {
		t.Fatalf("empty og_image = %q", empty.OGImage)
	}
}

// sitemapDocument is the decoded form used to prove the generated file is valid
// XML (encoding/xml would reject anything else).
type sitemapDocument struct {
	XMLName xml.Name `xml:"urlset"`
	URLs    []struct {
		Loc        string `xml:"loc"`
		LastMod    string `xml:"lastmod"`
		ChangeFreq string `xml:"changefreq"`
		Priority   string `xml:"priority"`
	} `xml:"url"`
}

func parseSitemap(t *testing.T, payload string) sitemapDocument {
	t.Helper()
	if !strings.HasPrefix(payload, xml.Header) {
		t.Fatalf("sitemap does not start with the XML declaration: %.40q", payload)
	}
	var document sitemapDocument
	if err := xml.Unmarshal([]byte(payload), &document); err != nil {
		t.Fatalf("sitemap is not valid XML: %v\n%s", err, payload)
	}
	return document
}

func TestBuildSitemap(t *testing.T) {
	published := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	payload, err := buildSitemap(seoSitemapInput{
		Base:      "https://shop.example.com/",
		UpdatedAt: published,
		Products:  []seoSitemapProduct{{ID: "p1", LastMod: published}},
		Spaces: []seoSitemapSpace{{
			Slug: "acme",
			Products: []seoSitemapProduct{
				{ID: "p9", LastMod: published},
				{ID: "p10"},
			},
		}},
	})
	if err != nil {
		t.Fatalf("buildSitemap: %v", err)
	}

	document := parseSitemap(t, payload)
	if len(document.URLs) != 5 {
		t.Fatalf("sitemap has %d urls, want 5: %s", len(document.URLs), payload)
	}
	locs := make([]string, 0, len(document.URLs))
	for _, entry := range document.URLs {
		locs = append(locs, entry.Loc)
	}
	want := []string{
		"https://shop.example.com/",
		"https://shop.example.com/products/p1",
		"https://shop.example.com/spaces/acme",
		"https://shop.example.com/spaces/acme/products/p9",
		"https://shop.example.com/spaces/acme/products/p10",
	}
	for index := range want {
		if locs[index] != want[index] {
			t.Fatalf("url[%d] = %q, want %q", index, locs[index], want[index])
		}
	}
	if document.URLs[1].LastMod != "2026-11-30T08:00:00Z" {
		t.Fatalf("lastmod = %q", document.URLs[1].LastMod)
	}
	// A product without a known timestamp must not emit a zero lastmod.
	if document.URLs[4].LastMod != "" {
		t.Fatalf("unknown lastmod was emitted as %q", document.URLs[4].LastMod)
	}
	if !strings.Contains(payload, `xmlns="`+seoSitemapNamespace+`"`) {
		t.Fatalf("sitemap is missing the sitemaps.org namespace: %s", payload)
	}
}

func TestBuildSitemapEscapesMarkup(t *testing.T) {
	payload, err := buildSitemap(seoSitemapInput{
		Base:   "https://shop.example.com",
		Spaces: []seoSitemapSpace{{Slug: "a&b", Products: []seoSitemapProduct{{ID: "p1"}}}},
	})
	if err != nil {
		t.Fatalf("buildSitemap: %v", err)
	}
	document := parseSitemap(t, payload)
	if len(document.URLs) != 3 {
		t.Fatalf("sitemap has %d urls: %s", len(document.URLs), payload)
	}
	if got := document.URLs[1].Loc; got != "https://shop.example.com/spaces/a&b" {
		t.Fatalf("escaped loc = %q", got)
	}
	if !strings.Contains(payload, "a&amp;b") {
		t.Fatalf("sitemap did not escape the ampersand: %s", payload)
	}
}

func TestBuildSitemapRespectsTheProtocolCeiling(t *testing.T) {
	products := make([]seoSitemapProduct, 0, seoSitemapMaxURLs+10)
	for index := 0; index < seoSitemapMaxURLs+10; index++ {
		products = append(products, seoSitemapProduct{ID: "p" + strconv.Itoa(index)})
	}
	payload, err := buildSitemap(seoSitemapInput{Base: "https://shop.example.com", Products: products})
	if err != nil {
		t.Fatalf("buildSitemap: %v", err)
	}
	document := parseSitemap(t, payload)
	if len(document.URLs) != seoSitemapMaxURLs {
		t.Fatalf("sitemap has %d urls, want the %d ceiling", len(document.URLs), seoSitemapMaxURLs)
	}
}

func TestBuildRobots(t *testing.T) {
	payload := buildRobots("https://shop.example.com/")
	for _, line := range []string{
		"User-agent: *",
		"Allow: /",
		"Allow: /products/",
		"Allow: /spaces/",
		"Disallow: /ops-*",
		"Disallow: /api/",
		"Disallow: /metrics",
		"Disallow: /healthz",
		"Disallow: /readyz",
		"Sitemap: https://shop.example.com/sitemap.xml",
	} {
		if !strings.Contains(payload, line+"\n") {
			t.Fatalf("robots.txt is missing the line %q:\n%s", line, payload)
		}
	}
	if !strings.HasSuffix(payload, "\n") {
		t.Fatalf("robots.txt must end with a newline: %q", payload)
	}
	// The Sitemap line must be an absolute URL, not a relative path.
	if strings.Contains(payload, "Sitemap: /sitemap.xml") {
		t.Fatalf("robots.txt points at a relative sitemap: %s", payload)
	}
}

// The handler tests below run through the real router so they also prove the
// five routes are registered. They use a nil database, which is why they only
// cover the paths that must fail before a query is issued.
func TestSEORoutesAnswerWithoutDatabase(t *testing.T) {
	handler := testApp().Handler()

	robotsRecorder := httptest.NewRecorder()
	handler.ServeHTTP(robotsRecorder, httptest.NewRequest(http.MethodGet, "https://shop.example.com/robots.txt", nil))
	if robotsRecorder.Code != http.StatusOK {
		t.Fatalf("robots status = %d, want 200; body = %s", robotsRecorder.Code, robotsRecorder.Body.String())
	}
	if contentType := robotsRecorder.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "text/plain") {
		t.Fatalf("robots Content-Type = %q", contentType)
	}
	if !strings.Contains(robotsRecorder.Body.String(), "Sitemap: https://shop.example.com/sitemap.xml") {
		t.Fatalf("robots body does not point at the sitemap: %s", robotsRecorder.Body.String())
	}

	siteRecorder := httptest.NewRecorder()
	handler.ServeHTTP(siteRecorder, httptest.NewRequest(http.MethodGet, "https://shop.example.com/seo/site", nil))
	if siteRecorder.Code != http.StatusOK {
		t.Fatalf("seo/site status = %d, want 200; body = %s", siteRecorder.Code, siteRecorder.Body.String())
	}
	var site map[string]any
	if err := json.Unmarshal(siteRecorder.Body.Bytes(), &site); err != nil {
		t.Fatalf("decode seo/site: %v", err)
	}
	for _, key := range []string{"title", "description", "canonical", "og_image"} {
		if _, ok := site[key]; !ok {
			t.Fatalf("seo/site is missing %q: %s", key, siteRecorder.Body.String())
		}
	}
	if site["canonical"] != "https://shop.example.com/" {
		t.Fatalf("seo/site canonical = %v", site["canonical"])
	}
	if site["title"] != "知屿 NOVER · 数字交付空间" {
		t.Fatalf("seo/site title = %v", site["title"])
	}

	sitemapRecorder := httptest.NewRecorder()
	handler.ServeHTTP(sitemapRecorder, httptest.NewRequest(http.MethodGet, "https://shop.example.com/sitemap.xml", nil))
	if sitemapRecorder.Code != http.StatusInternalServerError {
		t.Fatalf("sitemap without a database = %d, want 500", sitemapRecorder.Code)
	}
	if !strings.Contains(sitemapRecorder.Body.String(), `"code":"internal_error"`) {
		t.Fatalf("sitemap failure body = %s", sitemapRecorder.Body.String())
	}
}

func TestSEOProductRoutesRejectInvalidTargets(t *testing.T) {
	tests := []struct {
		name string
		path string
		code string
	}{
		{name: "invalid product id", path: "/seo/product/p%241", code: "product_not_found"},
		{name: "empty product id", path: "/seo/product/%20", code: "product_not_found"},
		{name: "invalid space slug", path: "/seo/spaces/a%24b/product/p1", code: "space_not_found"},
		{name: "empty space slug", path: "/seo/spaces/%20/product/p1", code: "space_not_found"},
	}

	handler := testApp().Handler()
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, test.path, nil))
			if recorder.Code != http.StatusNotFound {
				t.Fatalf("%s status = %d, want 404; body = %s", test.path, recorder.Code, recorder.Body.String())
			}
			if !strings.Contains(recorder.Body.String(), `"code":"`+test.code+`"`) {
				t.Fatalf("%s body = %s, want code %s", test.path, recorder.Body.String(), test.code)
			}
		})
	}
}
