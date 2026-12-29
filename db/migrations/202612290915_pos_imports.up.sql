-- #1677, slice 2: sales reports of another company's register that the owner
-- chose to keep. They are that register's record, shown beside AumKeeper's
-- own sales. Nothing here is an order, a stock movement or a ledger entry,
-- and nothing reads these tables into the books.
CREATE TABLE pos_imports (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    -- The owner's name for the register or store the report is from.
    register TEXT NOT NULL CHECK (register <> '' AND char_length(register) <= 60),
    kind TEXT NOT NULL CHECK (kind IN ('items', 'transactions', 'days')),
    file_name TEXT NOT NULL CHECK (char_length(file_name) <= 200),
    first_day DATE NOT NULL,
    last_day DATE NOT NULL,
    -- The last day it speaks for. A heading can name days that weren't over
    -- when the report was kept.
    through_day DATE NOT NULL,
    -- false: the rows are totals for first_day to last_day, which can't be split.
    by_day BOOLEAN NOT NULL,
    -- SHA-256 of the kept rows, and of them with how they were read; see
    -- posreport.Snapshot.
    sales_hash TEXT NOT NULL CHECK (sales_hash ~ '^[0-9a-f]{64}$'),
    fingerprint TEXT NOT NULL CHECK (fingerprint ~ '^[0-9a-f]{64}$'),
    row_count INTEGER NOT NULL CHECK (row_count > 0),
    skipped_count INTEGER NOT NULL CHECK (skipped_count >= 0),
    -- Amounts are in cents, or whole units for a currency without decimals.
    net_cents BIGINT NOT NULL,
    tax_cents BIGINT NOT NULL,
    stated_cents BIGINT, -- the report's own total, when it has one
    includes_tax BOOLEAN NOT NULL,
    -- What the owner was told may make the figures wrong. It is shown again
    -- wherever they are. unsure: no net profit may be given.
    unsure BOOLEAN NOT NULL,
    before_discounts BOOLEAN NOT NULL,
    tax_unclear BOOLEAN NOT NULL,
    cautions TEXT[] NOT NULL DEFAULT '{}',
    created_email TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (first_day <= through_day AND through_day <= last_day),
    CHECK (by_day OR through_day = last_day),
    CHECK (by_day OR last_day - first_day < 366),
    UNIQUE (workspace_id, id),
    -- The same sales of the same days are kept once in a business, under any
    -- register's name.
    CONSTRAINT pos_imports_fingerprint UNIQUE (workspace_id, fingerprint)
);

-- What a report says about one product or category on one day. Receipt
-- numbers, customers and cashiers are never stored.
CREATE TABLE pos_import_facts (
    import_id BIGINT NOT NULL,
    position INTEGER NOT NULL,
    workspace_id BIGINT NOT NULL,
    day DATE, -- NULL for a total over the import's whole period
    code TEXT NOT NULL,
    name TEXT NOT NULL,
    category TEXT NOT NULL,
    row_count INTEGER NOT NULL CHECK (row_count > 0),
    quantity_milli BIGINT NOT NULL,
    net_cents BIGINT NOT NULL,
    tax_cents BIGINT NOT NULL,
    cost_cents BIGINT, -- NULL when the report gives no cost
    PRIMARY KEY (import_id, position),
    FOREIGN KEY (workspace_id, import_id) REFERENCES pos_imports(workspace_id, id) ON DELETE CASCADE
);

-- Which import counts for a day of a register, also for a day on which it has
-- no sales. The key is the guard: two
-- imports can never both count for the same register and day, even when they
-- are saved at the same moment.
CREATE TABLE pos_import_days (
    workspace_id BIGINT NOT NULL,
    register_key TEXT NOT NULL CHECK (register_key = lower(register_key)),
    day DATE NOT NULL,
    import_id BIGINT NOT NULL,
    CONSTRAINT pos_import_days_once PRIMARY KEY (workspace_id, register_key, day),
    FOREIGN KEY (workspace_id, import_id) REFERENCES pos_imports(workspace_id, id) ON DELETE CASCADE
);
CREATE INDEX pos_import_days_import ON pos_import_days(import_id);

-- A kept report holds amounts, so it fixes the business's currency
-- (202612230330). Only the last line is new.
CREATE OR REPLACE FUNCTION workspace_has_amounts(ws BIGINT) RETURNS boolean
LANGUAGE sql VOLATILE AS $$
    SELECT EXISTS (SELECT 1 FROM products WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM price_tiers WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM prospect_menu_items WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM orders WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM parked_sales WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM imported_orders WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM pos_imports WHERE workspace_id = ws)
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
