DROP INDEX IF EXISTS idx_invoice_payments_request_key;
ALTER TABLE invoice_payments DROP COLUMN IF EXISTS request_key;
