-- v0.10.0: soft delete for webhook endpoints.
-- Deleting an endpoint must not erase its delivery history, so the row stays and
-- is hidden from the endpoint list. Dispatcher/replay joins exclude deleted rows.
-- Additive and idempotent: a previous binary keeps working because it simply
-- ignores the column (its DELETE would still cascade, so deploy together).

ALTER TABLE webhook_endpoints
    ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS webhook_endpoints_active_idx
    ON webhook_endpoints (tenant_id, created_at DESC)
    WHERE deleted_at IS NULL;
