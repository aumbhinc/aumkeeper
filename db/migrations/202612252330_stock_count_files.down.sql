-- An adjustment or undo that was posted stays, as an ordinary count.
ALTER TABLE stock_movements DROP COLUMN IF EXISTS undone;
DROP INDEX IF EXISTS idx_stock_counts_undoes;
ALTER TABLE stock_counts DROP COLUMN IF EXISTS undoes;
ALTER TABLE stock_counts DROP COLUMN IF EXISTS left_out;
ALTER TABLE stock_counts DROP COLUMN IF EXISTS source;
ALTER TABLE stock_counts DROP COLUMN IF EXISTS kind;
