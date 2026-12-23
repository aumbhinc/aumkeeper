DROP INDEX IF EXISTS idx_stock_movements_request_key;
ALTER TABLE stock_movements DROP COLUMN IF EXISTS request_key;
DROP INDEX IF EXISTS idx_ledger_entries_request_key;
ALTER TABLE ledger_entries DROP COLUMN IF EXISTS request_key;
