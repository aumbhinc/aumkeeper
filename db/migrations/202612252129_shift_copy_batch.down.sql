DROP INDEX IF EXISTS idx_shifts_copy_batch;
ALTER TABLE shifts DROP COLUMN IF EXISTS copy_batch;
DROP SEQUENCE IF EXISTS shift_copy_batches;
