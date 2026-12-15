-- A one-time key from the record-payment form (#583): submitting it twice
-- (double click, retry on a slow connection) records one payment. Empty
-- for payments recorded before this and by other paths; no backfill.
ALTER TABLE invoice_payments
    ADD COLUMN IF NOT EXISTS request_key TEXT NOT NULL DEFAULT '' CHECK (char_length(request_key) <= 64);
CREATE UNIQUE INDEX IF NOT EXISTS idx_invoice_payments_request_key
    ON invoice_payments(workspace_id, request_key) WHERE request_key <> '';
