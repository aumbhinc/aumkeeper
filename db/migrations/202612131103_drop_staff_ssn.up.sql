-- Staff SSN collection was removed (#42) and no code reads or writes these
-- columns any more; the encryption package that used them is gone too.
-- Drop them so no previously collected identifiers stay in the database
-- or its backups going forward (#553). This deletes their contents.
ALTER TABLE staff DROP COLUMN IF EXISTS ssn;
ALTER TABLE staff DROP COLUMN IF EXISTS ssn_last4;
