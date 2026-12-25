DROP INDEX IF EXISTS idx_products_request_key;
ALTER TABLE products DROP COLUMN IF EXISTS request_key;
