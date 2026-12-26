-- Stock counts from a file (#1747). kind is what the document does:
-- 'count' says what is on the shelf, 'adjustment' adds or takes away, and
-- 'undo' puts back what a posted one changed (undoes). source is the file's
-- name, and left_out what the file held that isn't in the count, so an owner
-- can still see it after posting.
ALTER TABLE stock_counts ADD COLUMN IF NOT EXISTS kind TEXT NOT NULL DEFAULT 'count'
    CHECK (kind IN ('count', 'adjustment', 'undo'));
ALTER TABLE stock_counts ADD COLUMN IF NOT EXISTS source TEXT NOT NULL DEFAULT '' CHECK (char_length(source) <= 200);
ALTER TABLE stock_counts ADD COLUMN IF NOT EXISTS left_out JSONB;
ALTER TABLE stock_counts ADD COLUMN IF NOT EXISTS undoes BIGINT REFERENCES stock_counts(id) ON DELETE CASCADE;
-- Marks both halves of a change that was undone, so a product that only an
-- undone count knew about says "not counted yet" again. Amounts never change.
ALTER TABLE stock_movements ADD COLUMN IF NOT EXISTS undone BOOLEAN NOT NULL DEFAULT false;
-- One count is undone once, however often the button is pressed.
CREATE UNIQUE INDEX IF NOT EXISTS idx_stock_counts_undoes ON stock_counts(undoes) WHERE undoes IS NOT NULL;
