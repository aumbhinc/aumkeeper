-- #1356: one-time form keys, so the add-product form and each row of a
-- product import add their product once. NULL means no repeat check.
ALTER TABLE products ADD COLUMN IF NOT EXISTS request_key TEXT;
CREATE UNIQUE INDEX IF NOT EXISTS idx_products_request_key
    ON products(workspace_id, request_key) WHERE request_key IS NOT NULL;
