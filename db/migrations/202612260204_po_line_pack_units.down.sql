-- Without the column a case line would read as single units: 2 cases of 12 as
-- 2 units at a case's cost. So this refuses to run once there is one.
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM purchase_order_lines WHERE pack_units <> 1) THEN
        RAISE EXCEPTION 'Some order lines count cases; dropping pack_units would turn them into single units';
    END IF;
END $$;
ALTER TABLE purchase_order_lines DROP CONSTRAINT IF EXISTS purchase_order_lines_stock_units;
ALTER TABLE purchase_order_lines DROP CONSTRAINT IF EXISTS purchase_order_lines_pack_units;
ALTER TABLE purchase_order_lines DROP COLUMN IF EXISTS pack_units;
