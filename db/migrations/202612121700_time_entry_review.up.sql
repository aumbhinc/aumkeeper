-- Reviewing and correcting time clock punches (#428).
--
-- version increases on every change so a stale or repeated form is refused
-- instead of overwriting newer times. reviewed_at marks hours a manager has
-- checked for payroll prep.
ALTER TABLE time_entries
    ADD COLUMN IF NOT EXISTS version INTEGER NOT NULL DEFAULT 1,
    ADD COLUMN IF NOT EXISTS reviewed_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS reviewed_by BIGINT REFERENCES users(id) ON DELETE SET NULL;

-- One row per manager action on a shift. The first correction's old_*
-- columns are the employee's original punches, so they are never lost.
CREATE TABLE IF NOT EXISTS time_entry_changes (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    entry_id BIGINT NOT NULL REFERENCES time_entries(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('added', 'corrected', 'reviewed')),
    old_clock_in TIMESTAMPTZ,
    old_clock_out TIMESTAMPTZ,
    new_clock_in TIMESTAMPTZ NOT NULL,
    new_clock_out TIMESTAMPTZ,
    reason TEXT NOT NULL DEFAULT '' CHECK (char_length(reason) <= 500),
    actor_user_id BIGINT REFERENCES users(id) ON DELETE SET NULL,
    actor_email TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT time_entry_changes_reason CHECK (kind = 'reviewed' OR char_length(trim(reason)) >= 3)
);
CREATE INDEX IF NOT EXISTS idx_time_entry_changes_entry ON time_entry_changes(entry_id, id);

-- The change record is append-only.
CREATE OR REPLACE FUNCTION time_entry_changes_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'time entry changes cannot be edited';
END $$;
DROP TRIGGER IF EXISTS time_entry_changes_no_update ON time_entry_changes;
CREATE TRIGGER time_entry_changes_no_update BEFORE UPDATE ON time_entry_changes
    FOR EACH ROW EXECUTE FUNCTION time_entry_changes_append_only();
