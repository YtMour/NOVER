-- v0.6.0: external refund webhook ledger and refund provenance on codes.
-- All statements are additive and safe for existing installations: legacy codes
-- keep an empty refund source (never refunded) and a NULL refund timestamp.

ALTER TABLE redeem_codes ADD COLUMN IF NOT EXISTS refund_source TEXT NOT NULL DEFAULT '';
ALTER TABLE redeem_codes ADD COLUMN IF NOT EXISTS refund_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE redeem_codes ADD COLUMN IF NOT EXISTS refunded_at TIMESTAMPTZ;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'redeem_codes_refund_source_check') THEN
        ALTER TABLE redeem_codes
            ADD CONSTRAINT redeem_codes_refund_source_check
            CHECK (refund_source IN ('', 'MANUAL', 'WEBHOOK')) NOT VALID;
    END IF;
END $$;

ALTER TABLE redeem_codes VALIDATE CONSTRAINT redeem_codes_refund_source_check;

-- Every delivered webhook is recorded once. The unique event_id is the
-- idempotency key: a replayed delivery inserts nothing and changes no row.
CREATE TABLE IF NOT EXISTS refund_webhook_events (
    id TEXT PRIMARY KEY,
    event_id TEXT NOT NULL UNIQUE,
    tenant_id TEXT REFERENCES tenants(id),
    order_ref TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL CHECK (status IN ('APPLIED', 'DUPLICATE', 'IGNORED', 'FAILED')),
    reason TEXT NOT NULL DEFAULT '',
    refunded_codes INTEGER NOT NULL DEFAULT 0,
    payload_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    received_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    processed_at TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS refund_webhook_events_order_ref_idx
    ON refund_webhook_events (order_ref);

CREATE INDEX IF NOT EXISTS refund_webhook_events_received_idx
    ON refund_webhook_events (received_at DESC);
