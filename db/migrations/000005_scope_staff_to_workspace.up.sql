-- Staff belong to a workspace. Rows created before workspaces existed keep
-- a NULL workspace_id and are not shown to any workspace until assigned:
--   UPDATE staff SET workspace_id = <id> WHERE workspace_id IS NULL;
ALTER TABLE staff ADD COLUMN IF NOT EXISTS workspace_id BIGINT
    REFERENCES workspaces(id) ON DELETE CASCADE;
CREATE INDEX IF NOT EXISTS idx_staff_workspace ON staff(workspace_id, last_name, first_name);

-- Email and employee code are unique within a workspace, not globally.
ALTER TABLE staff DROP CONSTRAINT IF EXISTS staff_email_key;
DROP INDEX IF EXISTS idx_staff_employee_code;
CREATE UNIQUE INDEX IF NOT EXISTS idx_staff_workspace_email ON staff(workspace_id, email);
CREATE UNIQUE INDEX IF NOT EXISTS idx_staff_workspace_employee_code ON staff(workspace_id, employee_code);
