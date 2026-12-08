ALTER TABLE invoices DROP CONSTRAINT IF EXISTS invoices_amount_paid_check;
ALTER TABLE invoices DROP COLUMN IF EXISTS amount_paid;
DROP TABLE IF EXISTS invoice_payments;
