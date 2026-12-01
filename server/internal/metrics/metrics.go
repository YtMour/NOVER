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

func escape(value string) string {
	value = strings.ReplaceAll(value, "\\", "\\\\")
	value = strings.ReplaceAll(value, "\"", "\\\"")
	value = strings.ReplaceAll(value, "\n", "\\n")
	if len(value) > 160 {
		value = value[:160]
	}
	return value
}
