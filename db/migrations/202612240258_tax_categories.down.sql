-- An older release would tax every product at the standard rate and could not
-- say which rate a past line was sold at, so this refuses to run once any
-- business has made a category. Without one, each line's share can be worked
-- out again from its order.
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM tax_categories) OR EXISTS (SELECT 1 FROM order_items WHERE tax_category IS NOT NULL) THEN
        RAISE EXCEPTION 'A business has tax categories; dropping them would change its prices and lose how past sales were taxed';
    END IF;
END $$;
DROP VIEW IF EXISTS sale_tax_lines;
ALTER TABLE sale_reversal_items DROP CONSTRAINT IF EXISTS sale_reversal_items_tax,
    DROP COLUMN IF EXISTS net_cents, DROP COLUMN IF EXISTS tax_cents;
ALTER TABLE order_items DROP CONSTRAINT IF EXISTS order_items_tax,
    DROP COLUMN IF EXISTS tax_category, DROP COLUMN IF EXISTS tax_kind, DROP COLUMN IF EXISTS tax_rate,
    DROP COLUMN IF EXISTS net_cents, DROP COLUMN IF EXISTS tax_cents;
DROP INDEX IF EXISTS products_by_tax_category;
ALTER TABLE products DROP CONSTRAINT IF EXISTS products_tax_category, DROP COLUMN IF EXISTS tax_category_id;
DROP TABLE IF EXISTS tax_categories;
