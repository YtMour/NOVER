-- v0.6.0: after-sales support tickets (buyer <-> operator conversation).
-- Additive and idempotent: no baseline column or table is modified, so older
-- deployments can roll back to a previous binary and keep working.
--
-- buyer_label stores a non-identifying label derived from the entitlement id
-- suffix (for example "权益 ···A1B2"); no email, phone or order data is kept in
-- this table. Messages are append-only; tickets cascade with their messages.

CREATE TABLE IF NOT EXISTS support_tickets (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES tenants(id),
    entitlement_id TEXT NOT NULL REFERENCES entitlements(id),
    product_id TEXT NOT NULL,
    category TEXT NOT NULL CHECK (category IN ('DOWNLOAD', 'LICENSE', 'REFUND', 'OTHER')),
    subject TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'OPEN' CHECK (status IN ('OPEN', 'PENDING', 'RESOLVED', 'CLOSED')),
    priority TEXT NOT NULL DEFAULT 'NORMAL' CHECK (priority IN ('LOW', 'NORMAL', 'HIGH')),
    buyer_label TEXT NOT NULL DEFAULT '',
    requester TEXT NOT NULL DEFAULT 'buyer',
    last_message_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS support_ticket_messages (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES tenants(id),
    ticket_id TEXT NOT NULL REFERENCES support_tickets(id) ON DELETE CASCADE,
    author_kind TEXT NOT NULL CHECK (author_kind IN ('BUYER', 'OPERATOR')),
    author_label TEXT NOT NULL,
    body TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Operator inbox: one tenant, filtered by status, newest activity first.
CREATE INDEX IF NOT EXISTS support_tickets_tenant_status_activity_idx
    ON support_tickets (tenant_id, status, last_message_at DESC);

-- Buyer side: one entitlement, newest activity first; also covers the
-- cross-entitlement 404 lookup that scopes on tenant_id + entitlement_id.
CREATE INDEX IF NOT EXISTS support_tickets_tenant_entitlement_activity_idx
    ON support_tickets (tenant_id, entitlement_id, last_message_at DESC);

CREATE INDEX IF NOT EXISTS support_tickets_entitlement_idx
    ON support_tickets (entitlement_id);

-- Conversation order inside a ticket; the buyer and operator both read the
-- same ascending timeline.
CREATE INDEX IF NOT EXISTS support_ticket_messages_ticket_created_idx
    ON support_ticket_messages (ticket_id, created_at);

CREATE INDEX IF NOT EXISTS support_ticket_messages_tenant_ticket_idx
    ON support_ticket_messages (tenant_id, ticket_id, created_at);
