-- v0.10.0: cover the cross-module deep-link filter.
-- `GET /audit-events?resource_id=` is an exact lookup inside one tenant; the
-- existing tenant/created index still scans every event of that tenant. This
-- partial index keeps resource focus cheap and ignores events without a target.

CREATE INDEX IF NOT EXISTS admin_events_tenant_resource_idx
    ON admin_events (tenant_id, resource_id, created_at DESC)
    WHERE resource_id <> '';
