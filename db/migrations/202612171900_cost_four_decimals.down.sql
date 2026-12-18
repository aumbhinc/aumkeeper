-- Undo #578's precision change. Costs are rounded back to cents, which
-- brings back the rounding drift between cost of goods and inventory.
ALTER TABLE order_items DROP COLUMN IF EXISTS cogs_cents;
ALTER TABLE stock_receipts
    ALTER COLUMN cost_before TYPE NUMERIC(12,2),
    ALTER COLUMN cost_after TYPE NUMERIC(12,2);
ALTER TABLE order_items ALTER COLUMN unit_cost_snapshot TYPE NUMERIC(14,2);
ALTER TABLE products ALTER COLUMN cost TYPE NUMERIC(12,2);
COMMENT ON COLUMN order_items.unit_cost_snapshot IS 'Catalog cost per single stock unit at order creation; NULL means unknown. Not a FIFO or weighted-average valuation.';
