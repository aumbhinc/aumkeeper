-- #1314: one-time form keys, so a double tap records a manual ledger entry
-- or a stock write-off or return once. NULL means no repeat check.
ALTER TABLE ledger_entries ADD COLUMN IF NOT EXISTS request_key TEXT;
CREATE UNIQUE INDEX IF NOT EXISTS idx_ledger_entries_request_key
    ON ledger_entries(workspace_id, request_key) WHERE request_key IS NOT NULL;
ALTER TABLE stock_movements ADD COLUMN IF NOT EXISTS request_key TEXT;
CREATE UNIQUE INDEX IF NOT EXISTS idx_stock_movements_request_key
    ON stock_movements(workspace_id, request_key) WHERE request_key IS NOT NULL;
