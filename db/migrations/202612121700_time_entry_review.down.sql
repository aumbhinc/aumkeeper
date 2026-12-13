DROP TRIGGER IF EXISTS time_entry_changes_no_update ON time_entry_changes;
DROP FUNCTION IF EXISTS time_entry_changes_append_only();
DROP TABLE IF EXISTS time_entry_changes;
ALTER TABLE time_entries
    DROP COLUMN IF EXISTS reviewed_by,
    DROP COLUMN IF EXISTS reviewed_at,
    DROP COLUMN IF EXISTS version;
