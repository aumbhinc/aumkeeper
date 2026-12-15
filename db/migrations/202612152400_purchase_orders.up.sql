-- Suppliers, purchase orders and receiving against them (#538, #457).
--
-- Ordering moves no stock: a purchase order is a plan until a delivery is
-- received against one of its lines. Receiving goes through the #434 receipt
-- path (stock_receipts), so stock, the stock movement, the averaged product
-- cost and the receipt stay one transaction; po_line_id links the receipt
-- to the line it filled. Lines keep ordered, received and cancelled units,
-- and received + cancelled can never pass ordered, so a line cannot be
-- over-received even by two deliveries at once. A supplier bill recorded
-- against an order posts to accounts payable through the existing
-- accounting receipt path; the bill and its journal are linked here once.
-- Nothing in this file deletes history: suppliers are archived, and a
-- product or supplier on an order cannot be removed.

CREATE TABLE suppliers (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    name TEXT NOT NULL CHECK (char_length(btrim(name)) BETWEEN 1 AND 120),
    contact_name TEXT NOT NULL DEFAULT '' CHECK (char_length(contact_name) <= 120),
    email TEXT NOT NULL DEFAULT '' CHECK (char_length(email) <= 254),
    phone TEXT NOT NULL DEFAULT '' CHECK (char_length(phone) <= 40),
    terms TEXT NOT NULL DEFAULT '' CHECK (char_length(terms) <= 120),
    lead_time_days INTEGER NOT NULL DEFAULT 0 CHECK (lead_time_days BETWEEN 0 AND 365),
    notes TEXT NOT NULL DEFAULT '' CHECK (char_length(notes) <= 1000),
    archived_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, id)
);
-- One live supplier per name in a business; an archived name can be reused.
CREATE UNIQUE INDEX suppliers_live_name ON suppliers(workspace_id, lower(btrim(name))) WHERE archived_at IS NULL;

CREATE TABLE purchase_orders (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    supplier_id BIGINT NOT NULL,
    -- The order's number in its business: PO-0001, PO-0002 ...
    number INTEGER NOT NULL CHECK (number > 0),
    status TEXT NOT NULL DEFAULT 'draft'
        CHECK (status IN ('draft', 'approved', 'sent', 'partly_received', 'received', 'cancelled')),
    expected_on DATE,
    note TEXT NOT NULL DEFAULT '' CHECK (char_length(note) <= 500),
    -- A one-time key from the form: creating twice makes one order.
    request_key TEXT NOT NULL CHECK (char_length(request_key) BETWEEN 16 AND 64),
    created_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    approved_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    approved_at TIMESTAMPTZ,
    sent_at TIMESTAMPTZ,
    cancelled_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, id),
    UNIQUE (workspace_id, number),
    UNIQUE (workspace_id, request_key),
    FOREIGN KEY (workspace_id, supplier_id) REFERENCES suppliers(workspace_id, id)
);
CREATE INDEX purchase_orders_supplier ON purchase_orders(workspace_id, supplier_id, id DESC);
CREATE INDEX purchase_orders_open ON purchase_orders(workspace_id, status) WHERE status IN ('draft', 'approved', 'sent', 'partly_received');

CREATE TABLE purchase_order_lines (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL,
    po_id BIGINT NOT NULL,
    product_id BIGINT NOT NULL,
    ordered_units INTEGER NOT NULL CHECK (ordered_units > 0 AND ordered_units <= 10000000),
    -- Agreed cost of one unit, in cents. The cost of a delivery can differ;
    -- the receipt records what was actually paid.
    unit_cost_cents BIGINT NOT NULL CHECK (unit_cost_cents >= 0 AND unit_cost_cents <= 99999999999),
    received_units INTEGER NOT NULL DEFAULT 0 CHECK (received_units >= 0),
    cancelled_units INTEGER NOT NULL DEFAULT 0 CHECK (cancelled_units >= 0),
    CHECK (received_units + cancelled_units <= ordered_units),
    UNIQUE (workspace_id, id),
    UNIQUE (workspace_id, po_id, product_id),
    FOREIGN KEY (workspace_id, po_id) REFERENCES purchase_orders(workspace_id, id) ON DELETE CASCADE,
    FOREIGN KEY (workspace_id, product_id) REFERENCES products(workspace_id, id)
);
CREATE INDEX purchase_order_lines_product ON purchase_order_lines(workspace_id, product_id);

-- The order line a receipt filled; NULL for receipts made on the product page.
ALTER TABLE stock_receipts ADD COLUMN po_line_id BIGINT;
ALTER TABLE stock_receipts ADD CONSTRAINT stock_receipts_po_line_fk
    FOREIGN KEY (workspace_id, po_line_id) REFERENCES purchase_order_lines(workspace_id, id);
CREATE INDEX stock_receipts_po_line ON stock_receipts(workspace_id, po_line_id) WHERE po_line_id IS NOT NULL;

-- A supplier bill recorded against an order. bill_key is the accounting
-- receipt key of its accounts-payable journal. One bill per form key, and one
-- per supplier invoice number, so an invoice is reconciled once.
CREATE TABLE purchase_order_bills (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL,
    po_id BIGINT NOT NULL,
    supplier_id BIGINT NOT NULL,
    bill_key TEXT NOT NULL CHECK (char_length(bill_key) BETWEEN 1 AND 120),
    invoice_ref TEXT NOT NULL DEFAULT '' CHECK (char_length(invoice_ref) <= 80),
    cents BIGINT NOT NULL CHECK (cents > 0),
    billed_on DATE NOT NULL,
    -- A bill above what had been received on the order is refused unless a
    -- manager accepts it on purpose (a bill-first delivery). The part beyond
    -- what had arrived, and why it was accepted, stay with the bill.
    ahead_cents BIGINT NOT NULL DEFAULT 0 CHECK (ahead_cents >= 0 AND ahead_cents <= cents),
    ahead_reason TEXT NOT NULL DEFAULT '' CHECK (char_length(ahead_reason) <= 200),
    CHECK ((ahead_cents > 0) = (btrim(ahead_reason) <> '')),
    request_key TEXT NOT NULL CHECK (char_length(request_key) BETWEEN 16 AND 64),
    created_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, request_key),
    UNIQUE (workspace_id, bill_key),
    FOREIGN KEY (workspace_id, po_id) REFERENCES purchase_orders(workspace_id, id) ON DELETE CASCADE,
    FOREIGN KEY (workspace_id, supplier_id) REFERENCES suppliers(workspace_id, id)
);
CREATE UNIQUE INDEX purchase_order_bills_invoice ON purchase_order_bills(workspace_id, supplier_id, lower(btrim(invoice_ref)))
    WHERE btrim(invoice_ref) <> '';
CREATE INDEX purchase_order_bills_po ON purchase_order_bills(workspace_id, po_id);
