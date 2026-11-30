package api

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Refund provenance is recorded on the redemption code for every refund path so
// operators can tell a manual console refund from an external platform webhook.
const (
	refundSourceManual  = "MANUAL"
	refundSourceWebhook = "WEBHOOK"
)

// markRefundProvenance stores how and why a redemption code was refunded. The
// caller has already moved the code to REFUNDED inside the same transaction, so
// the provenance, the status change, and the outbound webhook delivery commit
// or roll back together.
func (a *App) markRefundProvenance(ctx context.Context, tx pgx.Tx, codeID, tenantID, source, reason string) error {
	_, err := tx.Exec(ctx, `UPDATE redeem_codes SET refund_source=$3, refund_reason=$4, refunded_at=NOW() WHERE id=$1 AND tenant_id=$2`, codeID, tenantID, source, reason)
	if err != nil {
		return err
	}
	return a.enqueueWebhookEvent(ctx, tx, tenantID, "refund.applied", map[string]any{
		"code_id": codeID,
		"source":  source,
		"reason":  reason,
	})
}
