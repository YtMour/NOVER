-- v0.7.0: support ticket attachments + first-response/resolve SLA deadlines.
-- Additive and idempotent: the SLA columns stay nullable so a previous binary
-- keeps working, historical tickets are backfilled from created_at (24h first
-- response, 72h resolution), and attachments cascade with their ticket.
--
-- Attachments live in the private STORAGE_DIR volume under
-- tenants/{tenant_id}/support/{ticket_id}/{attachment_id}; the buyer-supplied
-- file name is display metadata only and never enters the storage path.

ALTER TABLE support_tickets
    ADD COLUMN IF NOT EXISTS first_response_due TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS resolve_due TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS first_responded_at TIMESTAMPTZ;

-- Backfill so list/detail responses never carry NULL deadlines for old rows.
UPDATE support_tickets
    SET first_response_due = created_at + interval '24 hours'
    WHERE first_response_due IS NULL;

UPDATE support_tickets
    SET resolve_due = created_at + interval '72 hours'
    WHERE resolve_due IS NULL;

CREATE TABLE IF NOT EXISTS support_ticket_attachments (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    ticket_id TEXT NOT NULL REFERENCES support_tickets(id) ON DELETE CASCADE,
    message_id TEXT REFERENCES support_ticket_messages(id) ON DELETE SET NULL,
    author_kind TEXT NOT NULL CHECK (author_kind IN ('BUYER', 'OPERATOR')),
    file_name TEXT NOT NULL,
    content_type TEXT NOT NULL,
    size_bytes BIGINT NOT NULL CHECK (size_bytes > 0 AND size_bytes <= 10485760),
    storage_key TEXT NOT NULL UNIQUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Detail view loads one ticket's attachments ordered by creation time.
CREATE INDEX IF NOT EXISTS support_ticket_attachments_ticket_idx
    ON support_ticket_attachments (tenant_id, ticket_id, created_at);
