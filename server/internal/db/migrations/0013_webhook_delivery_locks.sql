-- v0.9.1: explicit delivery locks for the outbound webhook dispatcher.
--
-- v0.9.0 claimed due rows with a single autocommit SELECT ... FOR UPDATE SKIP
-- LOCKED: the statement-level lock disappeared before the HTTP POST, so two API
-- instances could deliver the same row twice. The dispatcher now claims inside a
-- transaction and persists locked_at/locked_by on the row; a stale lock older
-- than the dispatch lease is reclaimed. Additive and idempotent.

ALTER TABLE webhook_deliveries ADD COLUMN IF NOT EXISTS locked_at TIMESTAMPTZ;
ALTER TABLE webhook_deliveries ADD COLUMN IF NOT EXISTS locked_by TEXT;

-- Claim query filters due PENDING rows whose lock is absent or stale.
CREATE INDEX IF NOT EXISTS webhook_deliveries_claim_idx
    ON webhook_deliveries (next_attempt_at)
    WHERE status = 'PENDING';
