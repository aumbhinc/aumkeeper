-- Restores the columns, empty. The dropped values cannot be recovered
-- except from a backup taken before the up migration ran.
ALTER TABLE staff ADD COLUMN IF NOT EXISTS ssn TEXT;
ALTER TABLE staff ADD COLUMN IF NOT EXISTS ssn_last4 TEXT;
