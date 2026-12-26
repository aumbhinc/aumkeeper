-- Repeating a day or a shift on other days (#1738) adds several draft shifts
-- in one step. Each step gets a number, kept on the shifts it added, so the
-- owner can take that step back: undo removes the shifts with that number
-- that are still drafts and were not changed since.
--
-- Additive only: the release before this one never reads the column.
CREATE SEQUENCE IF NOT EXISTS shift_copy_batches;
ALTER TABLE shifts ADD COLUMN IF NOT EXISTS copy_batch BIGINT;
CREATE INDEX IF NOT EXISTS idx_shifts_copy_batch ON shifts (workspace_id, copy_batch) WHERE copy_batch IS NOT NULL;
