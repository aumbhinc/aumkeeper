-- Operation Aum Global (#1338): each financial record carries the currency
-- it was made in. Every business so far keeps its amounts in US dollars, so
-- the constant default describes the existing rows. A constant default is
-- stored once for the table: no row is rewritten and no amount is touched.
ALTER TABLE orders ADD COLUMN currency TEXT NOT NULL DEFAULT 'USD';
ALTER TABLE invoices ADD COLUMN currency TEXT NOT NULL DEFAULT 'USD';
ALTER TABLE invoice_payments ADD COLUMN currency TEXT NOT NULL DEFAULT 'USD';
ALTER TABLE ledger_entries ADD COLUMN currency TEXT NOT NULL DEFAULT 'USD';
ALTER TABLE accounting_journals ADD COLUMN currency TEXT NOT NULL DEFAULT 'USD';
ALTER TABLE purchase_orders ADD COLUMN currency TEXT NOT NULL DEFAULT 'USD';
ALTER TABLE purchase_order_bills ADD COLUMN currency TEXT NOT NULL DEFAULT 'USD';
ALTER TABLE payroll_runs ADD COLUMN currency TEXT NOT NULL DEFAULT 'USD';

-- New rows take the currency of their business instead. The default goes, or
-- it would stamp USD on a business in another currency before the trigger
-- could tell that nobody had chosen it.
ALTER TABLE orders ALTER COLUMN currency DROP DEFAULT;
ALTER TABLE invoices ALTER COLUMN currency DROP DEFAULT;
ALTER TABLE invoice_payments ALTER COLUMN currency DROP DEFAULT;
ALTER TABLE ledger_entries ALTER COLUMN currency DROP DEFAULT;
ALTER TABLE accounting_journals ALTER COLUMN currency DROP DEFAULT;
ALTER TABLE purchase_orders ALTER COLUMN currency DROP DEFAULT;
ALTER TABLE purchase_order_bills ALTER COLUMN currency DROP DEFAULT;
ALTER TABLE payroll_runs ALTER COLUMN currency DROP DEFAULT;

CREATE FUNCTION stamp_record_currency() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    business TEXT;
BEGIN
    -- The foreign key takes this same lock a moment later. Taking it first
    -- makes a record wait for a currency change in progress and read its
    -- result (lock_workspace_currency holds FOR UPDATE), not the old value.
    SELECT w.currency INTO business FROM workspaces w WHERE w.id = NEW.workspace_id FOR KEY SHARE;
    IF NOT FOUND THEN
        NEW.currency := 'XXX'; -- no such business: the foreign key refuses the row
    ELSIF NEW.currency IS NULL THEN
        NEW.currency := business;
    ELSIF NEW.currency <> business THEN
        RAISE EXCEPTION 'A record in % cannot be saved for a business in %', NEW.currency, business
            USING ERRCODE = '23514', CONSTRAINT = 'record_currency_matches_business';
    END IF;
    RETURN NEW;
END $$;

CREATE FUNCTION keep_record_currency() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'The currency of a saved record cannot change'
        USING ERRCODE = '23514', CONSTRAINT = 'record_currency_fixed';
END $$;

CREATE TRIGGER orders_currency_stamp BEFORE INSERT ON orders
    FOR EACH ROW EXECUTE FUNCTION stamp_record_currency();
CREATE TRIGGER orders_currency_fixed BEFORE UPDATE OF currency ON orders
    FOR EACH ROW WHEN (OLD.currency IS DISTINCT FROM NEW.currency) EXECUTE FUNCTION keep_record_currency();
CREATE TRIGGER invoices_currency_stamp BEFORE INSERT ON invoices
    FOR EACH ROW EXECUTE FUNCTION stamp_record_currency();
CREATE TRIGGER invoices_currency_fixed BEFORE UPDATE OF currency ON invoices
    FOR EACH ROW WHEN (OLD.currency IS DISTINCT FROM NEW.currency) EXECUTE FUNCTION keep_record_currency();
CREATE TRIGGER invoice_payments_currency_stamp BEFORE INSERT ON invoice_payments
    FOR EACH ROW EXECUTE FUNCTION stamp_record_currency();
CREATE TRIGGER invoice_payments_currency_fixed BEFORE UPDATE OF currency ON invoice_payments
    FOR EACH ROW WHEN (OLD.currency IS DISTINCT FROM NEW.currency) EXECUTE FUNCTION keep_record_currency();
CREATE TRIGGER ledger_entries_currency_stamp BEFORE INSERT ON ledger_entries
    FOR EACH ROW EXECUTE FUNCTION stamp_record_currency();
CREATE TRIGGER ledger_entries_currency_fixed BEFORE UPDATE OF currency ON ledger_entries
    FOR EACH ROW WHEN (OLD.currency IS DISTINCT FROM NEW.currency) EXECUTE FUNCTION keep_record_currency();
CREATE TRIGGER accounting_journals_currency_stamp BEFORE INSERT ON accounting_journals
    FOR EACH ROW EXECUTE FUNCTION stamp_record_currency();
CREATE TRIGGER accounting_journals_currency_fixed BEFORE UPDATE OF currency ON accounting_journals
    FOR EACH ROW WHEN (OLD.currency IS DISTINCT FROM NEW.currency) EXECUTE FUNCTION keep_record_currency();
CREATE TRIGGER purchase_orders_currency_stamp BEFORE INSERT ON purchase_orders
    FOR EACH ROW EXECUTE FUNCTION stamp_record_currency();
CREATE TRIGGER purchase_orders_currency_fixed BEFORE UPDATE OF currency ON purchase_orders
    FOR EACH ROW WHEN (OLD.currency IS DISTINCT FROM NEW.currency) EXECUTE FUNCTION keep_record_currency();
CREATE TRIGGER purchase_order_bills_currency_stamp BEFORE INSERT ON purchase_order_bills
    FOR EACH ROW EXECUTE FUNCTION stamp_record_currency();
CREATE TRIGGER purchase_order_bills_currency_fixed BEFORE UPDATE OF currency ON purchase_order_bills
    FOR EACH ROW WHEN (OLD.currency IS DISTINCT FROM NEW.currency) EXECUTE FUNCTION keep_record_currency();
CREATE TRIGGER payroll_runs_currency_stamp BEFORE INSERT ON payroll_runs
    FOR EACH ROW EXECUTE FUNCTION stamp_record_currency();
CREATE TRIGGER payroll_runs_currency_fixed BEFORE UPDATE OF currency ON payroll_runs
    FOR EACH ROW WHEN (OLD.currency IS DISTINCT FROM NEW.currency) EXECUTE FUNCTION keep_record_currency();
