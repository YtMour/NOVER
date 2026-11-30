-- v0.6.0: download traceability (marker codes + request correlation).
-- Additive and idempotent: existing tickets/events keep empty markers and stay
-- readable, while new rows gain a buyer-facing trace code.

ALTER TABLE download_tickets ADD COLUMN IF NOT EXISTS marker TEXT NOT NULL DEFAULT '';
ALTER TABLE download_events ADD COLUMN IF NOT EXISTS marker TEXT NOT NULL DEFAULT '';
ALTER TABLE download_events ADD COLUMN IF NOT EXISTS request_id TEXT NOT NULL DEFAULT '';

-- Support looks events up by marker inside one tenant; the operator console
-- additionally filters by entitlement, which the baseline entitlement index
-- already covers.
CREATE INDEX IF NOT EXISTS download_events_tenant_marker_idx
    ON download_events(tenant_id, marker);

CREATE INDEX IF NOT EXISTS download_events_tenant_created_id_idx
    ON download_events(tenant_id, created_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS download_tickets_tenant_marker_idx
    ON download_tickets(tenant_id, marker)
    WHERE marker <> '';
