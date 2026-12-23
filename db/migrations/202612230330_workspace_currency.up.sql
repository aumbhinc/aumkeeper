-- Operation Aum Global (#1333): each business has a country and one currency.
-- Every business so far is American and keeps its amounts in US dollars
-- (#834), so the defaults describe the existing rows exactly.
ALTER TABLE workspaces ADD COLUMN country TEXT NOT NULL DEFAULT 'US'
    CONSTRAINT workspaces_country_code CHECK (country ~ '^[A-Z]{2}$');
ALTER TABLE workspaces ADD COLUMN currency TEXT NOT NULL DEFAULT 'USD'
    CONSTRAINT workspaces_currency_code CHECK (currency ~ '^[A-Z]{3}$');

-- Amounts are stored as plain numbers, so changing the currency would turn
-- $500 into Rs 500. Once a business has any priced or financial record its
-- currency is fixed. AumKeeper never converts amounts.
CREATE FUNCTION workspace_has_amounts(ws BIGINT) RETURNS boolean
LANGUAGE sql VOLATILE AS $$
    SELECT EXISTS (SELECT 1 FROM products WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM price_tiers WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM prospect_menu_items WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM orders WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM parked_sales WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM invoices WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM invoice_payments WHERE workspace_id = ws)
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

CREATE FUNCTION lock_workspace_currency() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    -- Every table above references workspaces, so adding a record takes a
    -- key-share lock on this row. FOR UPDATE waits for records being saved
    -- now and holds back new ones until this change is decided.
    PERFORM 1 FROM workspaces WHERE id = NEW.id FOR UPDATE;
    IF workspace_has_amounts(NEW.id) THEN
        RAISE EXCEPTION 'The currency of a business with recorded amounts cannot change'
            USING ERRCODE = '23514', CONSTRAINT = 'workspaces_currency_locked';
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER workspaces_currency_locked BEFORE UPDATE OF currency ON workspaces
    FOR EACH ROW WHEN (OLD.currency IS DISTINCT FROM NEW.currency)
    EXECUTE FUNCTION lock_workspace_currency();
