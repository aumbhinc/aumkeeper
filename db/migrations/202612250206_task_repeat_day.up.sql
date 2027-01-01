-- The day of the month a monthly task repeats on (#1691). A task due on the
-- 31st is due on the 28th in February; without this, March's date was worked
-- out from February's and stayed on the 28th. Empty means the day of its own
-- due date, as before, so existing tasks are left alone.
-- Nothing is rewritten. The check reads the table once under the lock, about
-- a quarter of a second for a million tasks. NOT VALID would not help: the
-- file is one transaction, so validating here would hold the same lock, and
-- the restore drill refuses a constraint left unvalidated.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS repeat_day SMALLINT CHECK (repeat_day BETWEEN 1 AND 31);
