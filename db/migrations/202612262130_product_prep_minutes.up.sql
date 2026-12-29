-- Dishes, part 3 (#1555): a dish's usual preparation time, in minutes.
--
-- NULL means the owner has set none, and nothing changes for that product.
-- When an online pickup order is accepted, the ready time offered is the
-- longest usual time among its lines; the owner can still change it. Every
-- existing row stays NULL, so the release before this one is unaffected.
ALTER TABLE products ADD COLUMN IF NOT EXISTS prep_minutes SMALLINT;

ALTER TABLE products ADD CONSTRAINT products_prep_minutes_range
    CHECK (prep_minutes IS NULL OR prep_minutes BETWEEN 1 AND 1440);
