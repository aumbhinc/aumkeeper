-- Draft and past orders brought in from another system (#1756). They are kept
-- apart from orders on purpose: nothing that counts sales, stock, money owed
-- or work to do reads these tables, so an imported draft can't be taken for
-- a sale. Confirming a draft places an ordinary order and points at it.
CREATE TABLE imported_orders (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('draft', 'historical')),
    state TEXT NOT NULL DEFAULT 'imported' CHECK (state IN ('imported', 'confirmed', 'discarded')),
    source TEXT NOT NULL DEFAULT 'shopify' CHECK (char_length(source) BETWEEN 1 AND 40),
    -- number is as the other system writes it ("#D10"); number_key is what
    -- makes two of them the same.
    number TEXT NOT NULL CHECK (char_length(number) BETWEEN 1 AND 60),
    number_key TEXT NOT NULL CHECK (char_length(number_key) BETWEEN 1 AND 60),
    order_date DATE NOT NULL,
    source_status TEXT NOT NULL DEFAULT '' CHECK (source_status IN ('', 'open', 'invoice_sent', 'completed')),
    invoice_sent TEXT NOT NULL DEFAULT '' CHECK (char_length(invoice_sent) <= 60),
    payment_status TEXT NOT NULL DEFAULT '' CHECK (char_length(payment_status) <= 40),
    fulfillment_status TEXT NOT NULL DEFAULT '' CHECK (char_length(fulfillment_status) <= 40),
    customer_id BIGINT REFERENCES customers(id) ON DELETE SET NULL,
    -- As written in the file, for an order whose customer isn't chosen yet.
    customer_name TEXT NOT NULL DEFAULT '' CHECK (char_length(customer_name) <= 300),
    customer_company TEXT NOT NULL DEFAULT '' CHECK (char_length(customer_company) <= 300),
    customer_email TEXT NOT NULL DEFAULT '' CHECK (char_length(customer_email) <= 300),
    customer_phone TEXT NOT NULL DEFAULT '' CHECK (char_length(customer_phone) <= 40),
    notes TEXT NOT NULL DEFAULT '' CHECK (char_length(notes) <= 2000),
    discount_cents BIGINT NOT NULL DEFAULT 0 CHECK (discount_cents >= 0),
    shipping_cents BIGINT NOT NULL DEFAULT 0 CHECK (shipping_cents >= 0),
    tax_cents BIGINT NOT NULL DEFAULT 0 CHECK (tax_cents >= 0),
    tax_inclusive BOOLEAN NOT NULL DEFAULT FALSE,
    total_cents BIGINT NOT NULL CHECK (total_cents >= 0),
    -- The order's date, money and lines as imported. Never changed by an edit.
    original JSONB NOT NULL,
    version INTEGER NOT NULL DEFAULT 1,
    order_id BIGINT REFERENCES orders(id) ON DELETE SET NULL,
    imported_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    closed_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    closed_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, id)
);
-- The same order is imported once. A discarded one can be brought in again.
CREATE UNIQUE INDEX imported_orders_once ON imported_orders(workspace_id, source, number_key) WHERE state <> 'discarded';
CREATE INDEX imported_orders_list ON imported_orders(workspace_id, kind, order_date DESC, id DESC);
CREATE INDEX imported_orders_customer ON imported_orders(customer_id) WHERE customer_id IS NOT NULL;
CREATE INDEX imported_orders_order ON imported_orders(order_id) WHERE order_id IS NOT NULL;

CREATE TABLE imported_order_lines (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL,
    imported_order_id BIGINT NOT NULL,
    position INTEGER NOT NULL CHECK (position >= 0),
    product_id BIGINT REFERENCES products(id) ON DELETE SET NULL,
    name TEXT NOT NULL CHECK (char_length(name) BETWEEN 1 AND 300),
    sku TEXT NOT NULL DEFAULT '' CHECK (char_length(sku) <= 100),
    barcode TEXT NOT NULL DEFAULT '' CHECK (char_length(barcode) <= 100),
    quantity INTEGER NOT NULL CHECK (quantity > 0),
    unit_price_cents BIGINT NOT NULL CHECK (unit_price_cents >= 0),
    discount_cents BIGINT NOT NULL DEFAULT 0 CHECK (discount_cents >= 0 AND discount_cents <= unit_price_cents * quantity),
    not_taxable BOOLEAN NOT NULL DEFAULT FALSE,
    UNIQUE (imported_order_id, position),
    FOREIGN KEY (workspace_id, imported_order_id) REFERENCES imported_orders(workspace_id, id) ON DELETE CASCADE
);
CREATE INDEX imported_order_lines_product ON imported_order_lines(product_id) WHERE product_id IS NOT NULL;

-- Imported amounts are in the business's currency, so they fix it too.
CREATE OR REPLACE FUNCTION workspace_has_amounts(ws BIGINT) RETURNS boolean
LANGUAGE sql VOLATILE AS $$
    SELECT EXISTS (SELECT 1 FROM products WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM price_tiers WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM prospect_menu_items WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM orders WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM parked_sales WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM imported_orders WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM invoices WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM invoice_payments WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM invoice_payment_returns WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM ledger_entries WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM accounting_journals WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM accounting_opening_drafts WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM purchase_orders WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM purchase_order_bills WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM stock_receipts WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM payroll_runs WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM staff WHERE workspace_id = ws AND wage <> 0)
        OR EXISTS (SELECT 1 FROM cash_drawer_days WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM cash_drawer_movements WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM bank_deposits WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM processor_settlements WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM pricing_checks WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM workspace_targets WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM workspace_target_changes WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM delegation_policies WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM delegation_decisions WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM delegation_spend WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM startup_plans WHERE workspace_id = ws)
$$;
