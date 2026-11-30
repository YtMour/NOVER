-- v0.9.0: outbound webhooks (tenant-configured HTTPS endpoints + delivery queue).
-- Additive and idempotent: two new tables plus their indexes, no baseline column
-- or table is modified, so a v0.8.x binary keeps working against this schema.
--
-- webhook_endpoints.secret_cipher holds the signing secret encrypted with the
-- same AES-GCM key derivation as operator MFA secrets (mfa.go); the plaintext is
-- only ever returned by the create/rotate-secret responses and never stored.
-- webhook_deliveries is the retry queue: one row per (endpoint, event) pair,
-- claimed by the dispatcher with FOR UPDATE SKIP LOCKED.

CREATE TABLE IF NOT EXISTS webhook_endpoints (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES tenants(id),
    name TEXT NOT NULL,
    url TEXT NOT NULL,
    secret_cipher TEXT NOT NULL,
    events TEXT[] NOT NULL,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    description TEXT NOT NULL DEFAULT '',
    last_delivery_at TIMESTAMPTZ,
    last_status TEXT,
    failure_count INTEGER NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT webhook_endpoints_events_not_empty CHECK (array_length(events, 1) > 0)
);

-- Operator console: one tenant, newest configured endpoint first. The same
-- leading column covers the per-tenant endpoint cap check.
CREATE INDEX IF NOT EXISTS webhook_endpoints_tenant_created_idx
    ON webhook_endpoints (tenant_id, created_at DESC);

-- Idempotent re-apply for installations that already created the table without
-- the array guard (the v0.9.0 branch is the only writer, so this is a no-op).
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'webhook_endpoints_events_not_empty') THEN
        ALTER TABLE webhook_endpoints
            ADD CONSTRAINT webhook_endpoints_events_not_empty
            CHECK (array_length(events, 1) > 0) NOT VALID;
    END IF;
END $$;

ALTER TABLE webhook_endpoints VALIDATE CONSTRAINT webhook_endpoints_events_not_empty;

CREATE TABLE IF NOT EXISTS webhook_deliveries (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES tenants(id),
    endpoint_id TEXT NOT NULL REFERENCES webhook_endpoints(id) ON DELETE CASCADE,
    event TEXT NOT NULL,
    payload JSONB NOT NULL,
    status TEXT NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING', 'DELIVERED', 'FAILED', 'DEAD')),
    attempts INTEGER NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    response_status INTEGER,
    last_error TEXT,
    delivered_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Delivery list in the console: tenant scoped, optionally filtered by endpoint
-- and status, newest first.
CREATE INDEX IF NOT EXISTS webhook_deliveries_tenant_status_next_idx
    ON webhook_deliveries (tenant_id, status, next_attempt_at);

CREATE INDEX IF NOT EXISTS webhook_deliveries_tenant_created_idx
    ON webhook_deliveries (tenant_id, created_at DESC);

-- Dispatcher poll: due PENDING rows across all tenants. Partial so the index
-- stays small once deliveries settle into DELIVERED/DEAD.
CREATE INDEX IF NOT EXISTS webhook_deliveries_pending_next_idx
    ON webhook_deliveries (next_attempt_at)
    WHERE status = 'PENDING';

CREATE INDEX IF NOT EXISTS webhook_deliveries_endpoint_created_idx
    ON webhook_deliveries (endpoint_id, created_at DESC);
