ALTER TABLE products ADD COLUMN IF NOT EXISTS online_published BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE products ADD COLUMN IF NOT EXISTS online_price NUMERIC(12,2) CHECK (online_price >= 0);
ALTER TABLE products ADD COLUMN IF NOT EXISTS online_pickup BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE products ADD COLUMN IF NOT EXISTS online_delivery BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE products ADD COLUMN IF NOT EXISTS online_shipping BOOLEAN NOT NULL DEFAULT FALSE;
CREATE INDEX IF NOT EXISTS products_online_catalog_idx ON products(workspace_id,id) WHERE online_published AND status = 'active';
