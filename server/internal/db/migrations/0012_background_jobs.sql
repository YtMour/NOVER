-- v0.9.0: durable background job queue (B line).
--
-- Additive and idempotent. One row is one unit of deferred work; the worker
-- claims a PENDING row with FOR UPDATE SKIP LOCKED, flips it to RUNNING, and
-- writes DONE/FAILED when it finishes. tenant_id is the hard scope: every query
-- in the API pins it to the verified operator session, never to request input.
--
-- run_at doubles as the retry schedule (a failed attempt pushes it forward),
-- locked_at/locked_by are diagnostic only, and result stays nullable so
-- PENDING rows carry no payload-sized state.

CREATE TABLE IF NOT EXISTS background_jobs (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    kind TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING', 'RUNNING', 'DONE', 'FAILED')),
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    result JSONB,
    attempts INTEGER NOT NULL DEFAULT 0,
    max_attempts INTEGER NOT NULL DEFAULT 3,
    run_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    locked_at TIMESTAMPTZ,
    locked_by TEXT,
    last_error TEXT,
    created_by TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Worker claim path: oldest due PENDING row first. Partial index on PENDING keeps
-- the scan small even when DONE rows accumulate for 24h exports.
CREATE INDEX IF NOT EXISTS background_jobs_claim_idx
    ON background_jobs (status, run_at)
    WHERE status = 'PENDING';

-- Operator list/debug path: newest first inside one tenant.
CREATE INDEX IF NOT EXISTS background_jobs_tenant_created_idx
    ON background_jobs (tenant_id, created_at DESC);
