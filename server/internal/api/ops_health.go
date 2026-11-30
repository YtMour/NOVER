package api

import (
	"net/http"
	"time"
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
	writeJSON(w, http.StatusOK, view)
}
