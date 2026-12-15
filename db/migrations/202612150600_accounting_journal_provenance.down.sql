DROP INDEX IF EXISTS accounting_journals_reverses_idx;
ALTER TABLE accounting_journals
    DROP CONSTRAINT IF EXISTS accounting_journals_reverses_other,
    DROP CONSTRAINT IF EXISTS accounting_journals_reverses_fk,
    DROP COLUMN IF EXISTS reverses_journal_id,
    DROP COLUMN IF EXISTS posted_by;
