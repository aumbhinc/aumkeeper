DROP INDEX IF EXISTS products_online_catalog_idx;
ALTER TABLE products DROP COLUMN IF EXISTS online_shipping, DROP COLUMN IF EXISTS online_delivery, DROP COLUMN IF EXISTS online_pickup, DROP COLUMN IF EXISTS online_price, DROP COLUMN IF EXISTS online_published;
