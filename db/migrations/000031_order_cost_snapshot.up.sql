-- NULL means historical cost is unavailable; never backfill from today's catalog.
ALTER TABLE order_items ADD COLUMN IF NOT EXISTS unit_cost_snapshot NUMERIC(14,2) CHECK (unit_cost_snapshot >= 0);
COMMENT ON COLUMN order_items.unit_cost_snapshot IS 'Catalog cost per single stock unit at order creation; NULL means unknown. Not a FIFO or weighted-average valuation.';
