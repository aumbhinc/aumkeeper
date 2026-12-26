-- With one person at night and a kitchen that closes after the night shift
-- starts, the owner confirms that a cook stays until it is closed (#1405).
-- This is the closing time they confirmed; another one asks again.
ALTER TABLE routine_settings ADD COLUMN cook_until SMALLINT CHECK (cook_until BETWEEN 0 AND 1439);
