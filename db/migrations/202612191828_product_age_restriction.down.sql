ALTER TABLE products DROP CONSTRAINT IF EXISTS products_age_restricted_offline;
ALTER TABLE products DROP CONSTRAINT IF EXISTS products_min_age_range;
ALTER TABLE products DROP COLUMN IF EXISTS min_age;
