-- Without the stamp every record reads as US dollars again, so this refuses
-- to run once any record is in another currency.
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM orders WHERE currency <> 'USD')
        OR EXISTS (SELECT 1 FROM invoices WHERE currency <> 'USD')
        OR EXISTS (SELECT 1 FROM invoice_payments WHERE currency <> 'USD')
        OR EXISTS (SELECT 1 FROM ledger_entries WHERE currency <> 'USD')
        OR EXISTS (SELECT 1 FROM accounting_journals WHERE currency <> 'USD')
        OR EXISTS (SELECT 1 FROM purchase_orders WHERE currency <> 'USD')
        OR EXISTS (SELECT 1 FROM purchase_order_bills WHERE currency <> 'USD')
        OR EXISTS (SELECT 1 FROM payroll_runs WHERE currency <> 'USD') THEN
        RAISE EXCEPTION 'A record is in a currency other than USD; dropping the column would relabel it';
    END IF;
END $$;
DROP TRIGGER IF EXISTS orders_currency_fixed ON orders;
DROP TRIGGER IF EXISTS orders_currency_stamp ON orders;
DROP TRIGGER IF EXISTS invoices_currency_fixed ON invoices;
DROP TRIGGER IF EXISTS invoices_currency_stamp ON invoices;
DROP TRIGGER IF EXISTS invoice_payments_currency_fixed ON invoice_payments;
DROP TRIGGER IF EXISTS invoice_payments_currency_stamp ON invoice_payments;
DROP TRIGGER IF EXISTS ledger_entries_currency_fixed ON ledger_entries;
DROP TRIGGER IF EXISTS ledger_entries_currency_stamp ON ledger_entries;
DROP TRIGGER IF EXISTS accounting_journals_currency_fixed ON accounting_journals;
DROP TRIGGER IF EXISTS accounting_journals_currency_stamp ON accounting_journals;
DROP TRIGGER IF EXISTS purchase_orders_currency_fixed ON purchase_orders;
DROP TRIGGER IF EXISTS purchase_orders_currency_stamp ON purchase_orders;
DROP TRIGGER IF EXISTS purchase_order_bills_currency_fixed ON purchase_order_bills;
DROP TRIGGER IF EXISTS purchase_order_bills_currency_stamp ON purchase_order_bills;
DROP TRIGGER IF EXISTS payroll_runs_currency_fixed ON payroll_runs;
DROP TRIGGER IF EXISTS payroll_runs_currency_stamp ON payroll_runs;
DROP FUNCTION IF EXISTS keep_record_currency();
DROP FUNCTION IF EXISTS stamp_record_currency();
ALTER TABLE payroll_runs DROP COLUMN IF EXISTS currency;
ALTER TABLE purchase_order_bills DROP COLUMN IF EXISTS currency;
ALTER TABLE purchase_orders DROP COLUMN IF EXISTS currency;
ALTER TABLE accounting_journals DROP COLUMN IF EXISTS currency;
ALTER TABLE ledger_entries DROP COLUMN IF EXISTS currency;
ALTER TABLE invoice_payments DROP COLUMN IF EXISTS currency;
ALTER TABLE invoices DROP COLUMN IF EXISTS currency;
ALTER TABLE orders DROP COLUMN IF EXISTS currency;
