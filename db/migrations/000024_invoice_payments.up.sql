-- Invoices can be paid in parts, by any method. Each payment is a row;
-- invoices.amount_paid is their sum. An invoice becomes 'paid' when the
-- payments reach its amount, dated by the last payment.
CREATE TABLE IF NOT EXISTS invoice_payments (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    invoice_id BIGINT NOT NULL REFERENCES invoices(id) ON DELETE CASCADE,
    paid_on DATE NOT NULL,
    amount NUMERIC(12,2) NOT NULL CHECK (amount > 0),
    method TEXT NOT NULL CHECK (method IN (
        'cash', 'card', 'check', 'bank_transfer', 'zelle', 'venmo', 'cashapp', 'paypal', 'other')),
    reference TEXT NOT NULL DEFAULT '' CHECK (char_length(reference) <= 100),
    note TEXT NOT NULL DEFAULT '' CHECK (char_length(note) <= 500),
    recorded_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    recorded_by_email TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_invoice_payments_invoice ON invoice_payments(invoice_id, paid_on);
CREATE INDEX IF NOT EXISTS idx_invoice_payments_ws_day ON invoice_payments(workspace_id, paid_on);

ALTER TABLE invoices ADD COLUMN IF NOT EXISTS amount_paid NUMERIC(12,2) NOT NULL DEFAULT 0;
ALTER TABLE invoices DROP CONSTRAINT IF EXISTS invoices_amount_paid_check;
ALTER TABLE invoices ADD CONSTRAINT invoices_amount_paid_check CHECK (amount_paid >= 0 AND amount_paid <= amount);

-- Invoices already marked paid get one payment for the full amount, so
-- the ledger and reports read the same as before.
INSERT INTO invoice_payments (workspace_id, invoice_id, paid_on, amount, method, note)
SELECT i.workspace_id, i.id, COALESCE(i.paid_on, i.issue_date), i.amount, 'other', 'Recorded before part payments'
FROM invoices i
WHERE i.status = 'paid' AND i.amount > 0
  AND NOT EXISTS (SELECT 1 FROM invoice_payments p WHERE p.invoice_id = i.id);
UPDATE invoices SET amount_paid = amount WHERE status = 'paid' AND amount_paid = 0;
