-- Staff daily operations, part 1: staff records linked to logins, and a
-- "check my work" step on tasks.

-- A staff record can belong to a team member's login, so they see their
-- own day. Linked by email when they first open My day.
ALTER TABLE staff ADD COLUMN IF NOT EXISTS user_id BIGINT REFERENCES users(id) ON DELETE SET NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_staff_workspace_user ON staff(workspace_id, user_id) WHERE user_id IS NOT NULL;

-- Tasks that need checking go to "submitted" when the person says they're
-- done; an owner or admin then approves (done) or sends them back.
ALTER TABLE tasks DROP CONSTRAINT IF EXISTS tasks_status_check;
ALTER TABLE tasks ADD CONSTRAINT tasks_status_check
    CHECK (status IN ('todo', 'in_progress', 'submitted', 'done', 'cancelled'));
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS needs_check BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS submitted_at TIMESTAMPTZ;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS checked_by BIGINT REFERENCES users(id) ON DELETE SET NULL;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS checked_at TIMESTAMPTZ;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS check_note TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks DROP CONSTRAINT IF EXISTS tasks_check_note_length;
ALTER TABLE tasks ADD CONSTRAINT tasks_check_note_length CHECK (char_length(check_note) <= 500);
CREATE INDEX IF NOT EXISTS idx_tasks_submitted ON tasks(workspace_id) WHERE status = 'submitted';
