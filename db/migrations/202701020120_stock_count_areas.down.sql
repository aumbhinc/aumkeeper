-- Totals stay in stock_count_lines; only what each area held is lost.
DROP INDEX IF EXISTS idx_stock_counts_joined;
ALTER TABLE stock_counts DROP COLUMN IF EXISTS joined_into;
DROP TABLE IF EXISTS stock_count_area_lines;
DROP TABLE IF EXISTS stock_count_areas;
