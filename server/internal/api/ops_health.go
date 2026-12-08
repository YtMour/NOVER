package api

import (
	"net/http"
	"time"

	metricspkg "github.com/YtMour/NOVER/server/internal/metrics"
)

// opsHealthView is the console health strip payload. Every count is scoped to
// the operator's tenant; there is no cross-tenant aggregate.
type opsHealthView struct {
	GeneratedAt      time.Time `json:"generated_at"`
	FailedWebhooks   int       `json:"failed_webhooks"`
	DeadWebhooks     int       `json:"dead_webhooks"`
	PendingWebhooks  int       `json:"pending_webhooks"`
	FailedExports    int       `json:"failed_exports"`
	ActiveExports    int       `json:"active_exports"`
	OpenTickets      int       `json:"open_tickets"`
	OverdueTickets   int       `json:"overdue_tickets"`
	UnrespondedFirst int       `json:"unresponded_first"`

	// Storage observation, added in v0.11.0 so the console strip can warn about
	// the private volume without a second round trip. The numbers are the same
	// cross-tenant aggregate /system/status and /metrics report: assets plus
	// support-ticket attachments, soft limit from STORAGE_SOFT_LIMIT_BYTES.
	// Observation only -- an over-limit state never blocks an upload.
	StorageUsedBytes      int64   `json:"storage_used_bytes"`
	StorageSoftLimitBytes int64   `json:"storage_soft_limit_bytes"`
	StorageUsageRatio     float64 `json:"storage_usage_ratio"`
	StorageOverSoftLimit  bool    `json:"storage_over_soft_limit"`
	// StorageError marks an unreadable aggregate. It is a flag rather than an
	// error response: the counters above stay valid, so the strip keeps working
	// and simply hides the storage warning.
	StorageError bool `json:"storage_error"`
}

// getOpsHealth handles GET /ops/health: one round trip for the console header so
// it does not have to fetch four lists to show a warning badge.
func (a *App) getOpsHealth(w http.ResponseWriter, r *http.Request) {
	identity, _ := operatorIdentityFromContext(r.Context())
	view := opsHealthView{GeneratedAt: time.Now().UTC()}
	err := a.db.QueryRow(r.Context(), `
		SELECT
			(SELECT COUNT(*) FROM webhook_deliveries WHERE tenant_id=$1 AND status='FAILED'),
			(SELECT COUNT(*) FROM webhook_deliveries WHERE tenant_id=$1 AND status='DEAD'),
			(SELECT COUNT(*) FROM webhook_deliveries WHERE tenant_id=$1 AND status='PENDING'),
			(SELECT COUNT(*) FROM background_jobs WHERE tenant_id=$1 AND kind='AUDIT_EXPORT' AND status='FAILED'),
			(SELECT COUNT(*) FROM background_jobs WHERE tenant_id=$1 AND kind='AUDIT_EXPORT' AND status IN ('PENDING','RUNNING')),
			(SELECT COUNT(*) FROM support_tickets WHERE tenant_id=$1 AND status IN ('OPEN','PENDING')),
			(SELECT COUNT(*) FROM support_tickets WHERE tenant_id=$1 AND status IN ('OPEN','PENDING') AND resolve_due < NOW()),
			(SELECT COUNT(*) FROM support_tickets WHERE tenant_id=$1 AND status='OPEN' AND first_responded_at IS NULL AND first_response_due < NOW())`,
		identity.TenantID).
		Scan(&view.FailedWebhooks, &view.DeadWebhooks, &view.PendingWebhooks, &view.FailedExports, &view.ActiveExports, &view.OpenTickets, &view.OverdueTickets, &view.UnrespondedFirst)
	if err != nil {
		a.logError(r, "load ops health failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The health summary could not be loaded.")
		return
	}
	// The storage aggregate degrades on its own: it reuses the /system/status
	// query and its 2s budget, so a slow or failing SUM cannot turn the whole
	// strip into an error while the counters are already known to be good.
	assetBytes, attachmentBytes, storageErr := a.storageUsageTotals(r.Context())
	if storageErr != nil {
		a.logError(r, "ops health storage aggregate failed", storageErr)
	}
	applyStorageHealth(&view, assetBytes, attachmentBytes, a.cfg.StorageSoftLimitBytes, storageErr)
	writeJSON(w, http.StatusOK, view)
}

// applyStorageHealth fills the storage fields of view. It is pure so the shape
// and the degradation contract are testable without a database: when usageErr
// is set the bytes fall back to zero, the ratio and the over-limit flag stay
// false, and storage_error marks the gap. The soft limit is operator
// configuration rather than a database fact, so it is reported either way.
func applyStorageHealth(view *opsHealthView, assetBytes, attachmentBytes, softLimitBytes int64, usageErr error) {
	view.StorageSoftLimitBytes = softLimitBytes
	if usageErr != nil {
		view.StorageUsedBytes = 0
		view.StorageUsageRatio = 0
		view.StorageOverSoftLimit = false
		view.StorageError = true
		return
	}
	usedBytes := assetBytes + attachmentBytes
	view.StorageUsedBytes = usedBytes
	view.StorageUsageRatio = metricspkg.StorageUsageRatio(usedBytes, softLimitBytes)
	view.StorageOverSoftLimit = metricspkg.StorageOverSoftLimit(usedBytes, softLimitBytes)
	view.StorageError = false
}
