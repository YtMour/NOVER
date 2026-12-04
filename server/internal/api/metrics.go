package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	metricspkg "github.com/YtMour/NOVER/server/internal/metrics"
	"github.com/go-chi/chi/v5/middleware"
)

// operationalMetricsTimeout bounds the read-only aggregate queries behind
// /metrics: a scrape must finish quickly even when PostgreSQL is slow, so a
// stuck query is abandoned and reported as nover_operational_metrics_ok 0.
const operationalMetricsTimeout = 2 * time.Second

// errOperationalMetricsUnavailable is returned when the API has no database
// pool to aggregate from (unit tests, or a boot that failed before wiring).
var errOperationalMetricsUnavailable = errors.New("operational metrics need a database pool")

// webhookDeliveryStatuses and auditExportStatuses mirror the CHECK constraints
// in migrations 0011_outbound_webhooks.sql (webhook_deliveries.status) and
// 0012_background_jobs.sql (background_jobs.status, kind = AUDIT_EXPORT).
// Redeem codes and entitlements reuse the same states as their migrations.
//
// They are seeded with zero so a status that never occurred still exposes a
// stable series: a dashboard rule on status="DEAD" then reads 0 instead of
// "no data".
var (
	webhookDeliveryStatuses = []string{"PENDING", "DELIVERED", "FAILED", "DEAD"}
	auditExportStatuses     = []string{
		backgroundJobStatusPending,
		backgroundJobStatusRunning,
		backgroundJobStatusDone,
		backgroundJobStatusFailed,
	}
)

// metrics serves the process-local Prometheus exposition text. It is public
// for scraping on the private API network; public deployments should restrict
// /metrics at the reverse proxy.
//
// The operational gauges are appended after the in-process HTTP metrics and
// never replace them: when the aggregate queries fail the handler still answers
// 200 with the HTTP metrics plus nover_operational_metrics_ok 0, because a
// monitoring endpoint must not turn a database blip into a scrape outage.
func (a *App) metricsHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	body := ""
	if a.metrics != nil {
		body = a.metrics.Render()
	}
	snapshot, err := a.operationalSnapshot(r.Context())
	if err != nil {
		if a.logger != nil {
			a.logger.Error("operational metrics snapshot failed",
				"request_id", middleware.GetReqID(r.Context()), "error", err)
		}
		body += metricspkg.RenderOperational(metricspkg.OperationalSnapshot{}, false)
	} else {
		body += metricspkg.RenderOperational(snapshot, true)
	}
	_, _ = w.Write([]byte(body))
}

// operationalSnapshot reads the cross-tenant operational counts. Every query is
// a plain aggregate with no tenant filter and no tenant label: /metrics is an
// operator-wide view, so per-tenant series would explode cardinality without
// being scraped by anything.
func (a *App) operationalSnapshot(ctx context.Context) (metricspkg.OperationalSnapshot, error) {
	if a.db == nil {
		return metricspkg.OperationalSnapshot{}, errOperationalMetricsUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, operationalMetricsTimeout)
	defer cancel()

	// Deliveries of soft-deleted endpoints are intentionally included: the rows
	// are retained as history, so the gauge adds up to the table.
	deliveries, err := a.countByStatus(ctx,
		`SELECT status, COUNT(*) FROM webhook_deliveries GROUP BY status`)
	if err != nil {
		return metricspkg.OperationalSnapshot{}, fmt.Errorf("count webhook deliveries: %w", err)
	}
	exports, err := a.countByStatus(ctx,
		`SELECT status, COUNT(*) FROM background_jobs WHERE kind = $1 GROUP BY status`,
		backgroundJobKindAuditExport)
	if err != nil {
		return metricspkg.OperationalSnapshot{}, fmt.Errorf("count audit exports: %w", err)
	}
	entitlementsActive, err := a.countScalar(ctx,
		`SELECT COUNT(*) FROM entitlements WHERE status = 'ACTIVE' AND valid_until > NOW()`)
	if err != nil {
		return metricspkg.OperationalSnapshot{}, fmt.Errorf("count active entitlements: %w", err)
	}
	redeemCodesAvailable, err := a.countScalar(ctx,
		`SELECT COUNT(*) FROM redeem_codes WHERE status = 'ASSIGNED' AND expires_at > NOW()`)
	if err != nil {
		return metricspkg.OperationalSnapshot{}, fmt.Errorf("count available redeem codes: %w", err)
	}
	// Storage observation. SUM over BIGINT is NUMERIC in PostgreSQL, so the cast
	// keeps the scan into int64 exact instead of relying on a numeric codec.
	// Audit export artifacts are intentionally absent: they are transient
	// background-job output pruned by the maintenance command.
	assetBytes, err := a.countScalar(ctx,
		`SELECT COALESCE(SUM(size_bytes), 0)::BIGINT FROM assets`)
	if err != nil {
		return metricspkg.OperationalSnapshot{}, fmt.Errorf("sum asset bytes: %w", err)
	}
	attachmentBytes, err := a.countScalar(ctx,
		`SELECT COALESCE(SUM(size_bytes), 0)::BIGINT FROM support_ticket_attachments`)
	if err != nil {
		return metricspkg.OperationalSnapshot{}, fmt.Errorf("sum support attachment bytes: %w", err)
	}
	return metricspkg.OperationalSnapshot{
		WebhookDeliveries:      seedStatusDefaults(webhookDeliveryStatuses, deliveries),
		AuditExports:           seedStatusDefaults(auditExportStatuses, exports),
		EntitlementsActive:     entitlementsActive,
		RedeemCodesAvailable:   redeemCodesAvailable,
		StorageAssetBytes:      assetBytes,
		StorageAttachmentBytes: attachmentBytes,
		StorageSoftLimitBytes:  a.cfg.StorageSoftLimitBytes,
	}, nil
}

// countByStatus runs one grouping aggregate. An unexpected status (one the
// schema allows but this build does not know) is kept rather than dropped, so
// the gauge always adds up to the table.
func (a *App) countByStatus(ctx context.Context, sql string, args ...any) (map[string]int64, error) {
	rows, err := a.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := make(map[string]int64)
	for rows.Next() {
		var status string
		var count int64
		if err := rows.Scan(&status, &count); err != nil {
			return nil, err
		}
		counts[status] = count
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return counts, nil
}

func (a *App) countScalar(ctx context.Context, sql string, args ...any) (int64, error) {
	var value int64
	if err := a.db.QueryRow(ctx, sql, args...).Scan(&value); err != nil {
		return 0, err
	}
	return value, nil
}

// seedStatusDefaults returns a copy of observed with every known status present
// at zero. It is pure so the status mapping is unit-testable without a database.
func seedStatusDefaults(known []string, observed map[string]int64) map[string]int64 {
	counts := make(map[string]int64, len(known)+len(observed))
	for _, status := range known {
		counts[status] = 0
	}
	for status, count := range observed {
		counts[status] = count
	}
	return counts
}
