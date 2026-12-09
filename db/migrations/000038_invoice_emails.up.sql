-- Invoice emails sent to customers (#64): every send is logged, and the
-- partial unique index keeps each automatic reminder to once per invoice,
-- even with several app machines.
CREATE TABLE IF NOT EXISTS invoice_emails (
    id           BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT      NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    invoice_id   BIGINT      NOT NULL REFERENCES invoices(id) ON DELETE CASCADE,
    kind         TEXT        NOT NULL CHECK (kind IN ('invoice', 'reminder', 'auto_overdue_1', 'auto_overdue_7')),
    to_email     TEXT        NOT NULL DEFAULT '',
    sent_by      TEXT        NOT NULL DEFAULT '',
    sent_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS invoice_emails_invoice_idx ON invoice_emails (workspace_id, invoice_id, sent_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS invoice_emails_auto_once ON invoice_emails (invoice_id, kind) WHERE kind LIKE 'auto_%';

-- Businesses choose whether overdue invoices get automatic reminders.
ALTER TABLE workspaces ADD COLUMN IF NOT EXISTS invoice_reminders BOOLEAN NOT NULL DEFAULT false;
