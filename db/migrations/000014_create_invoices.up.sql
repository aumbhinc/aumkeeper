-- Invoices for orders: at most one per order. The amount is copied from
-- the order when the invoice is issued.
CREATE TABLE IF NOT EXISTS invoices (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    -- Per-workspace sequence shown as INV-0001.
    number INTEGER NOT NULL CHECK (number > 0),
    order_id BIGINT NOT NULL REFERENCES orders(id) ON DELETE RESTRICT,
    issue_date DATE NOT NULL,
    due_date DATE NOT NULL CHECK (due_date >= issue_date),
    amount NUMERIC(14,2) NOT NULL CHECK (amount >= 0),
    status TEXT NOT NULL DEFAULT 'unpaid'
        CHECK (status IN ('unpaid', 'paid', 'void')),
    paid_on DATE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK ((status = 'paid') = (paid_on IS NOT NULL))
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_invoices_workspace_number ON invoices(workspace_id, number);
-- One invoice per order (a voided invoice still counts).
CREATE UNIQUE INDEX IF NOT EXISTS idx_invoices_order ON invoices(order_id);
