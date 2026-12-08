package api

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
)

// Server-side SEO output (v0.11). The buyer storefront (web/) is a client-side
// React app, so crawlers, chat unfurlers and link previews only ever see the
// HTML shell. These five public endpoints expose the same catalog data in the
// shapes crawlers actually parse: sitemap.xml, robots.txt, per-product meta +
// JSON-LD, and the default homepage meta.
//
// Everything here is read-only and public: the only data served is what
// /api/v1/products and /api/v1/spaces/{slug}/products already serve (ACTIVE
// products of ACTIVE tenants). No operator session, no tenant input from the
// client, no draft rows.

const (
	// seoTitleMaxRunes / seoDescriptionMaxRunes are the budgets search engines
	// measure in characters, not bytes: a CJK title costs one rune per glyph, so
	// truncation must happen after decoding.
	seoTitleMaxRunes       = 60
	seoDescriptionMaxRunes = 155

	// seoEllipsis is a single rune, which keeps "truncate to N" exactly N.
	seoEllipsis = "…"

	// seoDefaultScheme is used when nothing says otherwise: the API is normally
	// published behind a TLS terminator, so advertising http by default would be
	// the wrong guess for the common deployment.
	seoDefaultScheme = "https"

	// seoPublicBaseURLEnv is the explicit override. It is the supported way to
	// get plain http (local development) and the only way to force an origin that
	// differs from the request Host.
	seoPublicBaseURLEnv = "PUBLIC_BASE_URL"

	// seoMaxHostLength bounds a Host header before it is concatenated into a
	// document.
	seoMaxHostLength = 255

	// seoMaxPathParamRunes bounds {productID} / {spaceSlug}: real IDs are 36-char
	// UUIDs and slugs are far shorter, so anything longer cannot name a row.
	seoMaxPathParamRunes = 64

	// seoSitemapMaxURLs is the protocol ceiling (50 000 URLs / 50 MB). The sitemap
	// is a single file here, so the cap is applied twice: the SQL LIMIT bounds
	// what is read, the builder bounds what is written.
	seoSitemapMaxURLs = 50000

	// seoSitemapNamespace is required by the sitemaps.org protocol; a document
	// without it is rejected even though the XML itself parses.
	seoSitemapNamespace = "http://www.sitemaps.org/schemas/sitemap/0.9"

	// seoImageLimit caps the schema.org image[] list. Crawlers only use a handful
	// and og_image only needs the first.
	seoImageLimit = 5

	// seoCacheControl lets a CDN or crawler reuse a public document. It replaces
	// the global no-store set by the CORS middleware for these endpoints only.
	seoCacheControl = "public, max-age=600"

	seoXMLContentType  = "application/xml; charset=utf-8"
	seoTextContentType = "text/plain; charset=utf-8"
)

// seoSchemaContext is the JSON-LD vocabulary prefix.
const seoSchemaContext = "https://schema.org"

// seoSiteName mirrors SITE_NAME in web/src/lib/seo.ts. The storefront renders
// "<page> · 知屿 NOVER" titles in the browser, so the crawler-facing meta has to
// use the same brand suffix instead of inventing a second naming convention: a
// title that differs from what the visitor sees is exactly the drift SEO output
// must not have.
const seoSiteName = "知屿 NOVER"

// seoSiteTitle mirrors DEFAULT_TITLE in web/src/lib/seo.ts and the static
// <title> in web/index.html: the buyer default homepage has no page-specific
// title, so the platform title is what both crawlers and the tab should show.
const seoSiteTitle = seoSiteName + " · 数字交付空间"

// seoSiteDescription is the buyer homepage meta description. It is fixed copy,
// not tenant data, so a tenant rename can never push it over the 155 budget.
const seoSiteDescription = "知屿 NOVER 数字内容交付空间：用兑换码领取私有文件，查看版本与更新。"

// seoProductNameFallback is used when a product row somehow has an empty name;
// it matches the storefront's own fallback in ProductDetailPage.tsx.
const seoProductNameFallback = "商品详情"

// errSEODatabaseUnavailable is returned when the API has no pool to read the
// catalog from (unit tests, or a boot that failed before wiring).
var errSEODatabaseUnavailable = errors.New("seo endpoints need a database pool")

// The Markdown stripper below turns a product's detail (Markdown) into a plain
// sentence for the meta description fallback. It is deliberately lossy: the goal
// is readable text, not a faithful renderer.
var (
	seoFencePattern   = regexp.MustCompile("(?s)```.*?```")
	seoImagePattern   = regexp.MustCompile(`!\[([^\]]*)\]\([^)]*\)`)
	seoLinkPattern    = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	seoInlineCode     = regexp.MustCompile("`([^`]*)`")
	seoHeadingPattern = regexp.MustCompile(`(?m)^\s{0,3}#{1,6}\s*`)
	seoQuotePattern   = regexp.MustCompile(`(?m)^\s{0,3}>+\s*`)
	seoListPattern    = regexp.MustCompile(`(?m)^\s{0,3}(?:[-*+]|\d{1,3}[.)])\s+`)
	seoHTMLTagPattern = regexp.MustCompile(`<[^<>]{1,200}>`)
	seoEmphasisRuns   = regexp.MustCompile(`[*_~]{1,3}`)
)

// seoProductSEO is the response body of /seo/product/{productID} and
// /seo/spaces/{spaceSlug}/product/{productID}.
type seoProductSEO struct {
	Title       string            `json:"title"`
	Description string            `json:"description"`
	Canonical   string            `json:"canonical"`
	OGImage     string            `json:"og_image"`
	JSONLD      seoStructuredData `json:"json_ld"`
}

// seoSiteSEO is the response body of /seo/site.
type seoSiteSEO struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Canonical   string `json:"canonical"`
	OGImage     string `json:"og_image"`
}

// seoStructuredData is the JSON-LD payload. One object with a @graph array is
// the shape Google documents for a product page that also carries breadcrumbs.
type seoStructuredData struct {
	Context string           `json:"@context"`
	Graph   []map[string]any `json:"@graph"`
}

// seoImageRef is one stored screenshot ID; the builder derives the tenant-aware
// public path so the SEO output cannot drift from the catalog's image URLs.
type seoImageRef struct {
	ID string
}

// seoProductPageInput is everything the pure builder needs about one product.
// The handler fills it from read-only queries, which keeps every shaping rule
// (title/description budget, canonical path, JSON-LD) unit-testable without a
// database.
type seoProductPageInput struct {
	ProductID   string
	Name        string
	Description string
	Detail      string
	Images      []seoImageRef
	// SpaceSlug is empty for the default tenant; a merchant space puts the product
	// under /spaces/{slug}/products/{id} instead of /products/{id}.
	SpaceSlug string
	// SpaceLabel is the space name used in the breadcrumb and as the schema.org
	// seller; the title keeps the platform brand so it matches the rendered page.
	// Empty means the default tenant ("NOVER").
	SpaceLabel string
	Base       string
}

// seoSitemapProduct is one public product detail page.
type seoSitemapProduct struct {
	ID      string
	LastMod time.Time
}

// seoSitemapSpace is one ACTIVE merchant space plus its public products.
type seoSitemapSpace struct {
	// TenantID only groups the products before rendering; it is never printed.
	TenantID string
	Slug     string
	Products []seoSitemapProduct
}

// seoSitemapInput is the whole sitemap, already grouped by tenant.
type seoSitemapInput struct {
	Base      string
	UpdatedAt time.Time
	Products  []seoSitemapProduct
	Spaces    []seoSitemapSpace
}

// sitemapURLSet / sitemapURL mirror the sitemaps.org schema so encoding/xml does
// the escaping. Building the document by hand is how & or > in a product name
// turns into invalid XML.
type sitemapURLSet struct {
	XMLName xml.Name     `xml:"urlset"`
	Xmlns   string       `xml:"xmlns,attr"`
	URLs    []sitemapURL `xml:"url"`
}

type sitemapURL struct {
	Loc        string `xml:"loc"`
	LastMod    string `xml:"lastmod,omitempty"`
	ChangeFreq string `xml:"changefreq,omitempty"`
	Priority   string `xml:"priority,omitempty"`
}

// seoBaseURL resolves the absolute origin used by canonical links, Open Graph
// images, the robots.txt Sitemap line and every sitemap URL.
//
// Priority: PUBLIC_BASE_URL → STOREFRONT_URL → X-Forwarded-Proto + Host → https + Host.
// STOREFRONT_URL is the buyer-facing origin the repository already uses for the
// console's "open storefront" link, and in the default Compose topology the API
// listens on a different port than the storefront, so deriving the origin from
// the API Host would point sitemap/robots at URLs the storefront cannot serve.
// A configured value that does not parse as a bare http(s) origin is ignored
// rather than copied verbatim, so a typo can never poison canonical URLs with
// junk; the request-derived origin is the safe fallback.
func seoBaseURL(r *http.Request) string {
	for _, envName := range []string{seoPublicBaseURLEnv, "STOREFRONT_URL"} {
		if configured := normalizeSeoBaseURL(os.Getenv(envName)); configured != "" {
			return configured
		}
	}
	scheme := seoScheme(r.Header.Get("X-Forwarded-Proto"))
	host := sanitizeSeoHost(r.Host)
	if host == "" {
		return scheme + "://localhost"
	}
	return scheme + "://" + host
}

// normalizeSeoBaseURL accepts scheme://host[:port][/path] and nothing else. The
// path prefix is kept so a reverse proxy that mounts the API under /nover still
// gets correct absolute URLs.
func normalizeSeoBaseURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return ""
	}
	if parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host + strings.TrimRight(parsed.EscapedPath(), "/")
}

// seoScheme reads the first usable token of X-Forwarded-Proto. Proxies append to
// the header ("https, http"), and only the left-most value is the client-facing
// one.
func seoScheme(forwardedProto string) string {
	for _, value := range strings.Split(forwardedProto, ",") {
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "http":
			return "http"
		case "https":
			return "https"
		}
	}
	return seoDefaultScheme
}

// sanitizeSeoHost keeps Host safe for concatenation: only the characters a
// host:port or bracketed IPv6 literal needs survive, so a hostile Host header
// cannot inject markup into the XML or plain-text documents.
func sanitizeSeoHost(host string) string {
	host = strings.TrimSpace(host)
	if host == "" || len(host) > seoMaxHostLength {
		return ""
	}
	for _, char := range host {
		switch {
		case char >= 'a' && char <= 'z', char >= 'A' && char <= 'Z', char >= '0' && char <= '9':
		case char == '.', char == '-', char == ':', char == '[', char == ']':
		default:
			return ""
		}
	}
	return host
}

// seoURL joins an origin and an absolute path without doubling the slash.
func seoURL(base, path string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if path == "" || path == "/" {
		return base + "/"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return base + path
}

// seoPathParam validates a {productID} / {spaceSlug} segment before it reaches
// SQL. Anything that cannot name a public resource is rejected so the handlers
// answer the same 404 as a missing row and the endpoint never becomes a probing
// oracle for hidden rows.
func seoPathParam(value string, maxRunes int) (string, bool) {
	value = strings.TrimSpace(value)
	if value == "" || utf8.RuneCountInString(value) > maxRunes {
		return "", false
	}
	for _, char := range value {
		switch {
		case char >= 'a' && char <= 'z', char >= 'A' && char <= 'Z', char >= '0' && char <= '9':
		case char == '-', char == '_', char == '.':
		default:
			return "", false
		}
	}
	if strings.Contains(value, "..") {
		return "", false
	}
	return value, true
}

// seoCollapseWhitespace turns any run of whitespace (including the newlines of a
// Markdown body) into one space, so meta text is a single line.
func seoCollapseWhitespace(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// seoTruncate shortens text to at most max runes, appending the ellipsis when
// something was dropped. Counting runes, not bytes, is what keeps a CJK title
// inside the 60-character budget search engines measure.
func seoTruncate(text string, max int) string {
	text = seoCollapseWhitespace(text)
	if max <= 0 {
		return ""
	}
	if utf8.RuneCountInString(text) <= max {
		return text
	}
	if max == 1 {
		return seoEllipsis
	}
	runes := []rune(text)
	return strings.TrimRight(string(runes[:max-1]), " ") + seoEllipsis
}

// seoPlainText strips the Markdown a product detail is written in down to
// readable prose: code fences disappear, images keep their alt text, links keep
// their label, and the line-level markers (headings, quotes, lists) go away.
func seoPlainText(markdown string) string {
	text := seoFencePattern.ReplaceAllString(markdown, " ")
	text = seoImagePattern.ReplaceAllString(text, "$1")
	text = seoLinkPattern.ReplaceAllString(text, "$1")
	text = seoInlineCode.ReplaceAllString(text, "$1")
	text = seoHeadingPattern.ReplaceAllString(text, "")
	text = seoQuotePattern.ReplaceAllString(text, "")
	text = seoListPattern.ReplaceAllString(text, "")
	text = seoHTMLTagPattern.ReplaceAllString(text, " ")
	text = seoEmphasisRuns.ReplaceAllString(text, "")
	return seoCollapseWhitespace(text)
}

// seoProductTitle is "<name> · 知屿 NOVER" truncated to the title budget, which
// is the same shape ProductDetailPage.tsx sets at runtime. The space a product
// belongs to still appears in the breadcrumb and the schema.org seller, where it
// does not consume the title's 60-character budget.
func seoProductTitle(name string) string {
	title := seoCollapseWhitespace(name)
	if title == "" {
		title = seoProductNameFallback
	}
	return seoTruncate(title+" · "+seoSiteName, seoTitleMaxRunes)
}

// seoProductDescription prefers the operator-written short description and falls
// back to the leading prose of the Markdown detail.
func seoProductDescription(description, detail string) string {
	if text := seoCollapseWhitespace(description); text != "" {
		return seoTruncate(text, seoDescriptionMaxRunes)
	}
	if text := seoPlainText(detail); text != "" {
		return seoTruncate(text, seoDescriptionMaxRunes)
	}
	return ""
}

// seoDescriptionFallback keeps the field populated when a product has neither a
// description nor a detail: an empty meta description is worse than a generic
// one for both crawlers and unfurlers.
func seoDescriptionFallback(name string) string {
	title := seoCollapseWhitespace(name)
	if title == "" {
		title = "NOVER 数字产品"
	}
	return seoTruncate("查看 "+title+" 的产品资料、权益与交付说明。", seoDescriptionMaxRunes)
}

// seoProductCanonicalPath is the buyer page for a product: the default tenant is
// flat (/products/{id}), a merchant space is nested (/spaces/{slug}/products/{id}).
// Both match the routes registered in web/src/App.tsx.
func seoProductCanonicalPath(productID, spaceSlug string) string {
	if spaceSlug == "" {
		return "/products/" + productID
	}
	return "/spaces/" + spaceSlug + "/products/" + productID
}

// seoSpaceCanonicalPath is the public landing page of one merchant space.
func seoSpaceCanonicalPath(slug string) string {
	return "/spaces/" + slug
}

// seoImagePath mirrors productImageJSON: the default tenant keeps the short
// image route, a merchant space must be served under /api/v1/spaces/{slug}/...
// (that route is what resolves the tenant from the slug).
func seoImagePath(productID, imageID, spaceSlug string) string {
	if productID == "" || imageID == "" {
		return ""
	}
	if spaceSlug == "" {
		return "/api/v1/products/" + productID + "/images/" + imageID
	}
	return "/api/v1/spaces/" + spaceSlug + "/products/" + productID + "/images/" + imageID
}

// seoOfferNode marks the product as available without inventing a price. NOVER
// has no in-site payment (orders happen on an external platform), so a price
// would be fabricated data in structured markup — the schema.org Offer stays
// price-free and carries availability plus the seller instead.
func seoOfferNode(canonical, spaceLabel string) map[string]any {
	seller := seoCollapseWhitespace(spaceLabel)
	if seller == "" {
		seller = "NOVER"
	}
	return map[string]any{
		"@type":        "Offer",
		"url":          canonical,
		"availability": "https://schema.org/InStock",
		"seller":       map[string]any{"@type": "Organization", "name": seller},
	}
}

// seoBreadcrumbNode walks home → space → product. The default tenant has no
// listing page (the storefront serves /products/{id} directly), so its trail is
// two levels instead of three.
func seoBreadcrumbNode(base string, in seoProductPageInput, canonical, productName string) map[string]any {
	items := make([]map[string]any, 0, 3)
	items = append(items, map[string]any{
		"@type": "ListItem", "position": len(items) + 1,
		"name": "首页", "item": seoURL(base, "/"),
	})
	if in.SpaceSlug != "" {
		label := seoCollapseWhitespace(in.SpaceLabel)
		if label == "" {
			label = in.SpaceSlug
		}
		items = append(items, map[string]any{
			"@type": "ListItem", "position": len(items) + 1,
			"name": label, "item": seoURL(base, seoSpaceCanonicalPath(in.SpaceSlug)),
		})
	}
	items = append(items, map[string]any{
		"@type": "ListItem", "position": len(items) + 1,
		"name": productName, "item": canonical,
	})
	return map[string]any{"@type": "BreadcrumbList", "itemListElement": items}
}

// buildProductSEO turns one product into the meta + JSON-LD response. Every
// length rule and every URL shape lives here, so it is the single place a
// crawler-facing contract can be broken.
func buildProductSEO(in seoProductPageInput) seoProductSEO {
	base := strings.TrimRight(strings.TrimSpace(in.Base), "/")
	canonical := seoURL(base, seoProductCanonicalPath(in.ProductID, in.SpaceSlug))

	images := make([]string, 0, len(in.Images))
	for _, image := range in.Images {
		if path := seoImagePath(in.ProductID, image.ID, in.SpaceSlug); path != "" {
			images = append(images, seoURL(base, path))
		}
	}

	name := seoCollapseWhitespace(in.Name)
	if name == "" {
		name = seoProductNameFallback
	}
	description := seoProductDescription(in.Description, in.Detail)
	if description == "" {
		description = seoDescriptionFallback(name)
	}
	ogImage := ""
	if len(images) > 0 {
		ogImage = images[0]
	}

	product := map[string]any{
		"@type":       "Product",
		"@id":         canonical + "#product",
		"name":        name,
		"description": description,
		"sku":         in.ProductID,
		"url":         canonical,
		"image":       images,
		"offers":      seoOfferNode(canonical, in.SpaceLabel),
	}

	return seoProductSEO{
		Title:       seoProductTitle(in.Name),
		Description: description,
		Canonical:   canonical,
		OGImage:     ogImage,
		JSONLD: seoStructuredData{
			Context: seoSchemaContext,
			Graph:   []map[string]any{product, seoBreadcrumbNode(base, in, canonical, name)},
		},
	}
}

// buildSiteSEO describes the buyer default homepage. ogImage is already absolute
// (or empty): the site itself has no image row, the handler picks a catalogue
// screenshot when one exists.
func buildSiteSEO(base, ogImage string) seoSiteSEO {
	return seoSiteSEO{
		Title:       seoTruncate(seoSiteTitle, seoTitleMaxRunes),
		Description: seoSiteDescription,
		Canonical:   seoURL(base, "/"),
		OGImage:     ogImage,
	}
}

// seoLastMod formats a timestamp for <lastmod>. Zero means "unknown" and is
// omitted rather than emitted as a bogus 0001-01-01.
func seoLastMod(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	return at.UTC().Format(time.RFC3339)
}

// buildSitemap renders the document. The URL order is stable (homepage, default
// tenant products, then each space with its products) so a diff of two sitemaps
// shows what actually changed, and the ceiling is enforced instead of hoping the
// caller queried less.
func buildSitemap(in seoSitemapInput) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(in.Base), "/")
	document := sitemapURLSet{Xmlns: seoSitemapNamespace}

	appendURL := func(loc, lastMod, changeFreq, priority string) bool {
		if len(document.URLs) >= seoSitemapMaxURLs {
			return false
		}
		entry := sitemapURL{Loc: loc, ChangeFreq: changeFreq, Priority: priority}
		if lastMod = strings.TrimSpace(lastMod); lastMod != "" {
			entry.LastMod = lastMod
		}
		document.URLs = append(document.URLs, entry)
		return true
	}

	appendURL(seoURL(base, "/"), seoLastMod(in.UpdatedAt), "daily", "1.0")
	for _, product := range in.Products {
		if !appendURL(seoURL(base, seoProductCanonicalPath(product.ID, "")), seoLastMod(product.LastMod), "weekly", "0.8") {
			break
		}
	}
spaces:
	for _, space := range in.Spaces {
		if !appendURL(seoURL(base, seoSpaceCanonicalPath(space.Slug)), "", "weekly", "0.6") {
			break spaces
		}
		for _, product := range space.Products {
			if !appendURL(seoURL(base, seoProductCanonicalPath(product.ID, space.Slug)), seoLastMod(product.LastMod), "weekly", "0.8") {
				break spaces
			}
		}
	}

	payload, err := xml.MarshalIndent(document, "", "  ")
	if err != nil {
		return "", err
	}
	return xml.Header + string(payload) + "\n", nil
}

// buildRobots renders robots.txt. The Allow rules keep the buyer pages crawlable
// while the Disallow rules keep the operator console (ops-*), the JSON API, the
// metrics scrape target and the health probes out of indexes. Longest-match wins
// in the robots exclusion protocol, so "Allow: /" does not reopen anything
// Disallowed below it.
func buildRobots(base string) string {
	lines := []string{
		"User-agent: *",
		"Allow: /",
		"Allow: /products/",
		"Allow: /spaces/",
		"Disallow: /ops-*",
		"Disallow: /api/",
		"Disallow: /metrics",
		"Disallow: /healthz",
		"Disallow: /readyz",
		"",
		"Sitemap: " + seoURL(base, "/sitemap.xml"),
	}
	return strings.Join(lines, "\n") + "\n"
}

// writeSEOBody writes a crawler-facing document. It overrides the global
// Cache-Control: no-store so a CDN or crawler can reuse it; the payload contains
// only public catalog data.
func writeSEOBody(w http.ResponseWriter, contentType, payload string) {
	header := w.Header()
	header.Set("Content-Type", contentType)
	header.Set("Cache-Control", seoCacheControl)
	_, _ = io.WriteString(w, payload)
}

// seoSitemapSpacesSQL lists ACTIVE merchant spaces. The default tenant is
// excluded: it is served by "/" and by /products/{id}, never by /spaces/default.
const seoSitemapSpacesSQL = `SELECT id, slug FROM tenants WHERE status='ACTIVE' AND id <> $1 ORDER BY slug`

// seoSitemapProductsSQL reads the public product pages of every ACTIVE tenant in
// one round trip. The tenant join keeps suspended spaces (and their products)
// out of the sitemap; the row cap bounds memory on a huge catalogue.
const seoSitemapProductsSQL = `
	SELECT p.tenant_id, p.id, COALESCE(` + productPublishedAtSQL + `, p.created_at)
	FROM (SELECT p.id, p.tenant_id, p.created_at FROM products p WHERE p.status='ACTIVE' ORDER BY p.created_at DESC LIMIT $1) p
	JOIN tenants t ON t.id=p.tenant_id AND t.status='ACTIVE'
	ORDER BY p.created_at DESC`

// seoProductSQL loads one product for the SEO endpoints. Status is selected
// instead of filtered so a DRAFT/ARCHIVED row can be answered with the same 404
// as a missing row (the public contract is "ACTIVE only").
const seoProductSQL = `SELECT p.name, p.description, p.detail, p.status FROM products p WHERE p.tenant_id=$1 AND p.id=$2`

// seoProductImagesSQL lists the screenshots in operator order, capped so a
// product with 200 images does not inflate the JSON-LD.
const seoProductImagesSQL = `SELECT pi.id FROM product_images pi WHERE pi.tenant_id=$1 AND pi.product_id=$2 ORDER BY pi.sort_order, pi.created_at, pi.id LIMIT $3`

// seoSiteImageSQL picks the leading screenshot of the newest ACTIVE default
// tenant product as the homepage og_image. It returns no rows when the catalogue
// is empty, which leaves og_image "".
const seoSiteImageSQL = `
	SELECT pi.product_id, pi.id
	FROM product_images pi
	JOIN products p ON p.id=pi.product_id AND p.tenant_id=pi.tenant_id AND p.status='ACTIVE'
	WHERE pi.tenant_id=$1
	ORDER BY COALESCE(` + productPublishedAtSQL + `, p.created_at) DESC, pi.sort_order, pi.created_at
	LIMIT 1`

// sitemap serves GET /sitemap.xml.
func (a *App) sitemap(w http.ResponseWriter, r *http.Request) {
	payload, err := a.renderSitemap(r.Context(), seoBaseURL(r))
	if err != nil {
		a.logError(r, "build sitemap failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The sitemap could not be generated.")
		return
	}
	writeSEOBody(w, seoXMLContentType, payload)
}

// renderSitemap reads the catalogue and renders the document with the same
// ACTIVE-only visibility rules as the public catalog API.
func (a *App) renderSitemap(ctx context.Context, base string) (string, error) {
	if a.db == nil {
		return "", errSEODatabaseUnavailable
	}
	spaces, err := a.seoSitemapActiveSpaces(ctx)
	if err != nil {
		return "", err
	}
	products, err := a.seoSitemapProductsByTenant(ctx, seoSitemapMaxURLs)
	if err != nil {
		return "", err
	}
	for index := range spaces {
		spaces[index].Products = products[spaces[index].TenantID]
	}
	return buildSitemap(seoSitemapInput{
		Base:      base,
		UpdatedAt: seoNewestLastMod(products),
		Products:  products[defaultTenantID],
		Spaces:    spaces,
	})
}

// seoNewestLastMod is the freshest publication across the catalogue. It is used
// as the homepage <lastmod>: the landing page changes whenever a product does,
// and the schema has no site-level timestamp to read instead.
func seoNewestLastMod(grouped map[string][]seoSitemapProduct) time.Time {
	var newest time.Time
	for _, products := range grouped {
		for _, product := range products {
			if product.LastMod.After(newest) {
				newest = product.LastMod
			}
		}
	}
	return newest
}

// seoSitemapActiveSpaces lists the ACTIVE merchant spaces; the default tenant is
// excluded because it is served by "/" and /products/{id}, never /spaces/default.
func (a *App) seoSitemapActiveSpaces(ctx context.Context) ([]seoSitemapSpace, error) {
	rows, err := a.db.Query(ctx, seoSitemapSpacesSQL, defaultTenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	spaces := make([]seoSitemapSpace, 0)
	for rows.Next() {
		var space seoSitemapSpace
		if err := rows.Scan(&space.TenantID, &space.Slug); err != nil {
			return nil, err
		}
		spaces = append(spaces, space)
	}
	return spaces, rows.Err()
}

// seoSitemapProductsByTenant groups the ACTIVE product pages by tenant id.
func (a *App) seoSitemapProductsByTenant(ctx context.Context, limit int) (map[string][]seoSitemapProduct, error) {
	rows, err := a.db.Query(ctx, seoSitemapProductsSQL, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	grouped := make(map[string][]seoSitemapProduct)
	for rows.Next() {
		var tenantID string
		var product seoSitemapProduct
		if err := rows.Scan(&tenantID, &product.ID, &product.LastMod); err != nil {
			return nil, err
		}
		grouped[tenantID] = append(grouped[tenantID], product)
	}
	return grouped, rows.Err()
}

// robots serves GET /robots.txt.
func (a *App) robots(w http.ResponseWriter, r *http.Request) {
	writeSEOBody(w, seoTextContentType, buildRobots(seoBaseURL(r)))
}

// seoSite serves GET /seo/site: the meta tags of the buyer default homepage.
func (a *App) seoSite(w http.ResponseWriter, r *http.Request) {
	base := seoBaseURL(r)
	ogImage := ""
	if a.db != nil {
		var productID, imageID string
		err := a.db.QueryRow(r.Context(), seoSiteImageSQL, defaultTenantID).Scan(&productID, &imageID)
		switch {
		case err == nil:
			ogImage = seoURL(base, seoImagePath(productID, imageID, ""))
		case !errors.Is(err, pgx.ErrNoRows):
			// A missing screenshot is normal on an empty catalogue; a real read error
			// still answers 200 with the rest of the meta instead of failing the page.
			a.logError(r, "load seo site image failed", err)
		}
	}
	w.Header().Set("Cache-Control", seoCacheControl)
	writeJSON(w, http.StatusOK, buildSiteSEO(base, ogImage))
}

// seoProduct serves GET /seo/product/{productID} for the default tenant.
func (a *App) seoProduct(w http.ResponseWriter, r *http.Request) {
	a.writeProductSEO(w, r, defaultTenantID, "", "")
}

// seoSpaceProduct serves GET /seo/spaces/{spaceSlug}/product/{productID}.
func (a *App) seoSpaceProduct(w http.ResponseWriter, r *http.Request) {
	slug, ok := seoPathParam(chi.URLParam(r, "spaceSlug"), seoMaxPathParamRunes)
	if !ok {
		writeError(w, http.StatusNotFound, "space_not_found", "This space is not available.")
		return
	}
	if a.db == nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "This product could not be loaded.")
		return
	}
	tenantID, tenantName, found, err := a.resolveActiveTenantBySlug(r.Context(), slug)
	if err != nil {
		a.logError(r, "load seo space failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "This product could not be loaded.")
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "space_not_found", "This space is not available.")
		return
	}
	a.writeProductSEO(w, r, tenantID, slug, tenantName)
}

// writeProductSEO loads one product and answers with its meta document. Only
// ACTIVE products are public: a DRAFT or ARCHIVED row is indistinguishable from
// a missing one.
func (a *App) writeProductSEO(w http.ResponseWriter, r *http.Request, tenantID, spaceSlug, spaceLabel string) {
	productID, ok := seoPathParam(chi.URLParam(r, "productID"), seoMaxPathParamRunes)
	if !ok {
		writeError(w, http.StatusNotFound, "product_not_found", "This product is not available.")
		return
	}
	input, found, err := a.loadProductSEO(r.Context(), tenantID, productID, spaceSlug, spaceLabel)
	if err != nil {
		a.logError(r, "load seo product failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "This product could not be loaded.")
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "product_not_found", "This product is not available.")
		return
	}
	input.Base = seoBaseURL(r)
	w.Header().Set("Cache-Control", seoCacheControl)
	writeJSON(w, http.StatusOK, buildProductSEO(input))
}

// loadProductSEO reads the product profile and its screenshots. found is false
// for a missing or non-ACTIVE row.
func (a *App) loadProductSEO(ctx context.Context, tenantID, productID, spaceSlug, spaceLabel string) (seoProductPageInput, bool, error) {
	if a.db == nil {
		return seoProductPageInput{}, false, errSEODatabaseUnavailable
	}
	input := seoProductPageInput{ProductID: productID, SpaceSlug: spaceSlug, SpaceLabel: spaceLabel}
	var status string
	err := a.db.QueryRow(ctx, seoProductSQL, tenantID, productID).
		Scan(&input.Name, &input.Description, &input.Detail, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return seoProductPageInput{}, false, nil
	}
	if err != nil {
		return seoProductPageInput{}, false, err
	}
	if status != "ACTIVE" {
		return seoProductPageInput{}, false, nil
	}
	rows, err := a.db.Query(ctx, seoProductImagesSQL, tenantID, productID, seoImageLimit)
	if err != nil {
		return seoProductPageInput{}, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var image seoImageRef
		if err := rows.Scan(&image.ID); err != nil {
			return seoProductPageInput{}, false, err
		}
		input.Images = append(input.Images, image)
	}
	if err := rows.Err(); err != nil {
		return seoProductPageInput{}, false, err
	}
	return input, true, nil
}
