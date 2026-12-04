// Package metrics implements a tiny Prometheus text-format registry for NOVER.
// It intentionally avoids third-party dependencies and keeps label cardinality
// low by using chi route patterns rather than raw URLs.
package metrics

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type requestKey struct {
	method string
	route  string
	status int
}

// Registry collects process-local HTTP metrics.
type Registry struct {
	mu       sync.Mutex
	requests map[requestKey]uint64
	inflight atomic.Int64
	started  time.Time
	version  string
	commit   string
}

func New(version, commit string) *Registry {
	return &Registry{
		requests: make(map[requestKey]uint64),
		started:  time.Now(),
		version:  version,
		commit:   commit,
	}
}

// Begin marks one in-flight request and returns a callback that records its
// final status. Callers should defer the callback immediately after Begin.
func (r *Registry) Begin() func(method, route string, status int) {
	r.inflight.Add(1)
	return func(method, route string, status int) {
		r.inflight.Add(-1)
		if route == "" {
			route = "unmatched"
		}
		key := requestKey{method: method, route: route, status: status}
		r.mu.Lock()
		r.requests[key]++
		r.mu.Unlock()
	}
}

// Render returns Prometheus text exposition format.
func (r *Registry) Render() string {
	r.mu.Lock()
	keys := make([]requestKey, 0, len(r.requests))
	for key := range r.requests {
		keys = append(keys, key)
	}
	counts := make(map[requestKey]uint64, len(r.requests))
	for key, count := range r.requests {
		counts[key] = count
	}
	r.mu.Unlock()
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].route != keys[j].route {
			return keys[i].route < keys[j].route
		}
		if keys[i].method != keys[j].method {
			return keys[i].method < keys[j].method
		}
		return keys[i].status < keys[j].status
	})

	var builder strings.Builder
	builder.WriteString("# HELP nover_http_requests_total HTTP requests handled by the API.\n")
	builder.WriteString("# TYPE nover_http_requests_total counter\n")
	for _, key := range keys {
		builder.WriteString(fmt.Sprintf("nover_http_requests_total{method=%q,route=%q,status=%q} %d\n",
			escape(key.method), escape(key.route), strconv.Itoa(key.status), counts[key]))
	}
	builder.WriteString("# HELP nover_http_requests_in_flight Requests currently being handled.\n")
	builder.WriteString("# TYPE nover_http_requests_in_flight gauge\n")
	builder.WriteString(fmt.Sprintf("nover_http_requests_in_flight %d\n", r.inflight.Load()))
	builder.WriteString("# HELP nover_uptime_seconds Process uptime in seconds.\n")
	builder.WriteString("# TYPE nover_uptime_seconds gauge\n")
	builder.WriteString(fmt.Sprintf("nover_uptime_seconds %.0f\n", time.Since(r.started).Seconds()))
	builder.WriteString("# HELP nover_build_info Build identity labels.\n")
	builder.WriteString("# TYPE nover_build_info gauge\n")
	builder.WriteString(fmt.Sprintf("nover_build_info{version=%q,commit=%q} 1\n", escape(r.version), escape(r.commit)))
	return builder.String()
}

// OperationalSnapshot is the cross-tenant operational aggregate behind
// /metrics. The API layer produces it from read-only SQL and renders it here so
// the exposition format stays in one place.
//
// Status gauges are status -> count maps without a tenant label: the snapshot is
// an all-tenants rollup, so its cardinality is bounded by the schema's own
// status enums instead of growing with tenants.
type OperationalSnapshot struct {
	WebhookDeliveries    map[string]int64
	AuditExports         map[string]int64
	EntitlementsActive   int64
	RedeemCodesAvailable int64
	// Storage bytes are cross-tenant SUM(size_bytes) over the two file tables:
	// assets (delivery files) and support_ticket_attachments (ticket uploads).
	// Audit export artifacts are excluded on purpose: they are transient
	// background-job output that the maintenance command prunes, so counting
	// them would make the gauge drift away from the volume an operator sizes.
	StorageAssetBytes      int64
	StorageAttachmentBytes int64
	StorageSoftLimitBytes  int64
}

// StorageUsedBytes is the observed total of the private volume: assets plus
// support-ticket attachments, across every tenant.
func (s OperationalSnapshot) StorageUsedBytes() int64 {
	return s.StorageAssetBytes + s.StorageAttachmentBytes
}

// StorageUsageRatio returns used/limit as a fraction capped at 1 so the value
// stays a 0-1 gauge. A zero (or negative) soft limit means "not configured", so
// the ratio is 0 instead of a division by zero.
func StorageUsageRatio(usedBytes, softLimitBytes int64) float64 {
	if softLimitBytes <= 0 || usedBytes <= 0 {
		return 0
	}
	ratio := float64(usedBytes) / float64(softLimitBytes)
	if ratio > 1 {
		return 1
	}
	return ratio
}

// StorageOverSoftLimit reports whether a configured soft limit is exceeded. It
// is observation only: callers warn, they never block an upload.
func StorageOverSoftLimit(usedBytes, softLimitBytes int64) bool {
	return softLimitBytes > 0 && usedBytes > softLimitBytes
}

// RenderOperational renders the operational gauges as Prometheus text. ok is
// false when the database snapshot could not be read: only the health marker is
// emitted then, so a scrape never sees stale or invented counts.
func RenderOperational(snapshot OperationalSnapshot, ok bool) string {
	var builder strings.Builder
	builder.WriteString("# HELP nover_operational_metrics_ok Whether the operational gauge snapshot was read from PostgreSQL.\n")
	builder.WriteString("# TYPE nover_operational_metrics_ok gauge\n")
	if !ok {
		builder.WriteString("nover_operational_metrics_ok 0\n")
		return builder.String()
	}
	builder.WriteString("nover_operational_metrics_ok 1\n")
	writeStatusGauge(&builder, "nover_webhook_deliveries", "Webhook delivery rows by status across all tenants.",
		snapshot.WebhookDeliveries)
	writeStatusGauge(&builder, "nover_audit_exports", "Asynchronous audit export jobs by status across all tenants.",
		snapshot.AuditExports)
	writeValueGauge(&builder, "nover_entitlements_active", "Entitlements that are ACTIVE and not yet expired across all tenants.",
		snapshot.EntitlementsActive)
	writeValueGauge(&builder, "nover_redeem_codes_available", "Redeem codes still ASSIGNED and not yet expired across all tenants.",
		snapshot.RedeemCodesAvailable)
	// Storage observation. The soft limit is operator configuration, not a
	// database fact, but it is emitted with the other gauges so one scrape
	// carries both the usage and the threshold it is compared against.
	usedBytes := snapshot.StorageUsedBytes()
	writeValueGauge(&builder, "nover_storage_used_bytes", "Private-volume bytes used by delivery assets and support attachments across all tenants.",
		usedBytes)
	writeValueGauge(&builder, "nover_storage_asset_bytes", "Private-volume bytes held by delivery assets across all tenants.",
		snapshot.StorageAssetBytes)
	writeValueGauge(&builder, "nover_storage_attachment_bytes", "Private-volume bytes held by support-ticket attachments across all tenants.",
		snapshot.StorageAttachmentBytes)
	writeValueGauge(&builder, "nover_storage_soft_limit_bytes", "Configured storage soft limit in bytes; 0 means no soft limit is observed.",
		snapshot.StorageSoftLimitBytes)
	writeFloatGauge(&builder, "nover_storage_usage_ratio", "Storage used divided by the soft limit as a 0-1 fraction; 0 when no soft limit is configured.",
		StorageUsageRatio(usedBytes, snapshot.StorageSoftLimitBytes))
	writeFlagGauge(&builder, "nover_storage_over_soft_limit", "1 when storage usage exceeds the soft limit. Observation only: uploads are never blocked.",
		StorageOverSoftLimit(usedBytes, snapshot.StorageSoftLimitBytes))
	return builder.String()
}

// writeStatusGauge emits one gauge with a single status label. Statuses are
// sorted so consecutive scrapes diff cleanly, and any status the caller seeded
// with zero stays visible.
func writeStatusGauge(builder *strings.Builder, name, help string, counts map[string]int64) {
	builder.WriteString("# HELP " + name + " " + help + "\n")
	builder.WriteString("# TYPE " + name + " gauge\n")
	statuses := make([]string, 0, len(counts))
	for status := range counts {
		statuses = append(statuses, status)
	}
	sort.Strings(statuses)
	for _, status := range statuses {
		builder.WriteString(fmt.Sprintf("%s{status=\"%s\"} %d\n", name, escape(status), counts[status]))
	}
}

func writeValueGauge(builder *strings.Builder, name, help string, value int64) {
	builder.WriteString("# HELP " + name + " " + help + "\n")
	builder.WriteString("# TYPE " + name + " gauge\n")
	builder.WriteString(fmt.Sprintf("%s %d\n", name, value))
}

// writeFloatGauge emits a fractional gauge rounded to 4 decimals: enough to
// trend a storage ratio, and short enough to keep scrape diffs readable.
func writeFloatGauge(builder *strings.Builder, name, help string, value float64) {
	builder.WriteString("# HELP " + name + " " + help + "\n")
	builder.WriteString("# TYPE " + name + " gauge\n")
	builder.WriteString(name + " " + strconv.FormatFloat(value, 'f', 4, 64) + "\n")
}

// writeFlagGauge emits a 0/1 gauge so a dashboard rule reads 0 instead of "no
// data" while the condition is false.
func writeFlagGauge(builder *strings.Builder, name, help string, set bool) {
	value := int64(0)
	if set {
		value = 1
	}
	writeValueGauge(builder, name, help, value)
}

func escape(value string) string {
	value = strings.ReplaceAll(value, "\\", "\\\\")
	value = strings.ReplaceAll(value, "\"", "\\\"")
	value = strings.ReplaceAll(value, "\n", "\\n")
	if len(value) > 160 {
		value = value[:160]
	}
	return value
}
