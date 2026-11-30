-- v0.7.0: tenant-scoped operator notification center.
-- Additive only: new table plus four PL/pgSQL triggers that append one row per
-- interesting event. Triggers perform no network calls and never copy secrets:
-- titles/bodies are derived from ids, subjects and categories already stored by
-- the support, refund-webhook and download-traceability tables (0005-0007).
--
-- Everything below is safe to re-apply: the table/index are IF NOT EXISTS, the
-- functions are CREATE OR REPLACE and every trigger is dropped before creation.

CREATE TABLE IF NOT EXISTS operator_notifications (
    id TEXT PRIMARY KEY DEFAULT gen_random_uuid()::text,
    tenant_id TEXT NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('TICKET_CREATED', 'TICKET_REPLIED', 'REFUND_APPLIED', 'DOWNLOAD_FAILED')),
    title TEXT NOT NULL,
    body TEXT NOT NULL,
    resource_type TEXT NOT NULL,
    resource_id TEXT NOT NULL,
    read_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Operator list: newest first inside one tenant; unread counts reuse the same
-- leading columns. Read state is only ever a timestamp, never a delete.
CREATE INDEX IF NOT EXISTS operator_notifications_tenant_idx
    ON operator_notifications (tenant_id, read_at, created_at DESC);

-- --- TICKET_CREATED --------------------------------------------------------
-- One notification per new support ticket; the subject is capped at 200
-- characters so a long buyer subject cannot bloat the notification body.

CREATE OR REPLACE FUNCTION nover_notify_ticket_created() RETURNS trigger AS $$
BEGIN
    INSERT INTO operator_notifications (tenant_id, kind, title, body, resource_type, resource_id)
    VALUES (
        NEW.tenant_id,
        'TICKET_CREATED',
        '新售后工单：' || left(NEW.subject, 120),
        left('类别：' || NEW.category || ' · ' || NEW.subject, 200),
        'support_ticket',
        NEW.id
    );
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS nover_notify_ticket_created_trg ON support_tickets;
CREATE TRIGGER nover_notify_ticket_created_trg
    AFTER INSERT ON support_tickets
    FOR EACH ROW EXECUTE FUNCTION nover_notify_ticket_created();

-- --- TICKET_REPLIED --------------------------------------------------------
-- Only buyer messages notify, and only when the ticket already had at least one
-- message: the first buyer message is created together with the ticket, so the
-- count check keeps TICKET_REPLIED from duplicating TICKET_CREATED.

CREATE OR REPLACE FUNCTION nover_notify_ticket_replied() RETURNS trigger AS $$
DECLARE
    message_count INTEGER;
BEGIN
    IF NEW.author_kind <> 'BUYER' THEN
        RETURN NULL;
    END IF;
    SELECT COUNT(*) INTO message_count
    FROM support_ticket_messages
    WHERE ticket_id = NEW.ticket_id AND tenant_id = NEW.tenant_id;
    IF message_count <= 1 THEN
        RETURN NULL;
    END IF;
    INSERT INTO operator_notifications (tenant_id, kind, title, body, resource_type, resource_id)
    VALUES (
        NEW.tenant_id,
        'TICKET_REPLIED',
        '买家回复了工单',
        left(NEW.body, 200),
        'support_ticket',
        NEW.ticket_id
    );
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS nover_notify_ticket_replied_trg ON support_ticket_messages;
CREATE TRIGGER nover_notify_ticket_replied_trg
    AFTER INSERT ON support_ticket_messages
    FOR EACH ROW EXECUTE FUNCTION nover_notify_ticket_replied();

-- --- REFUND_APPLIED --------------------------------------------------------
-- The webhook ledger inserts the row as IGNORED and promotes it to APPLIED once
-- codes were revoked. Rows without a tenant (unmatched order) stay silent
-- because operator_notifications.tenant_id is NOT NULL.

CREATE OR REPLACE FUNCTION nover_notify_refund_applied() RETURNS trigger AS $$
BEGIN
    IF NEW.status <> 'APPLIED' OR OLD.status = 'APPLIED' THEN
        RETURN NULL;
    END IF;
    IF NEW.tenant_id IS NULL OR NEW.tenant_id = '' THEN
        RETURN NULL;
    END IF;
    INSERT INTO operator_notifications (tenant_id, kind, title, body, resource_type, resource_id)
    VALUES (
        NEW.tenant_id,
        'REFUND_APPLIED',
        '外部退款已收权：' || left(COALESCE(NEW.order_ref, ''), 120),
        left('订单 ' || COALESCE(NEW.order_ref, '') || ' 已退款，权益已收回（' || NEW.refunded_codes || ' 个兑换码）', 200),
        'refund_order',
        NEW.id
    );
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS nover_notify_refund_applied_trg ON refund_webhook_events;
CREATE TRIGGER nover_notify_refund_applied_trg
    AFTER UPDATE OF status ON refund_webhook_events
    FOR EACH ROW EXECUTE FUNCTION nover_notify_refund_applied();

-- --- DOWNLOAD_FAILED -------------------------------------------------------
-- Only failed downloads notify; successful/expired traces stay in the audit
-- surface and out of the bell.

CREATE OR REPLACE FUNCTION nover_notify_download_failed() RETURNS trigger AS $$
BEGIN
    IF NEW.result <> 'FAILED' THEN
        RETURN NULL;
    END IF;
    INSERT INTO operator_notifications (tenant_id, kind, title, body, resource_type, resource_id)
    VALUES (
        NEW.tenant_id,
        'DOWNLOAD_FAILED',
        '下载失败：' || left(NEW.asset_id, 120),
        left(NEW.asset_id, 200),
        'download_event',
        NEW.id
    );
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS nover_notify_download_failed_trg ON download_events;
CREATE TRIGGER nover_notify_download_failed_trg
    AFTER INSERT ON download_events
    FOR EACH ROW EXECUTE FUNCTION nover_notify_download_failed();
