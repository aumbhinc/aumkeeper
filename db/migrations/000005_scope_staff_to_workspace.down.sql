DROP INDEX IF EXISTS idx_staff_workspace_employee_code;
DROP INDEX IF EXISTS idx_staff_workspace_email;
CREATE UNIQUE INDEX IF NOT EXISTS idx_staff_employee_code ON staff(employee_code);
ALTER TABLE staff ADD CONSTRAINT staff_email_key UNIQUE (email);
DROP INDEX IF EXISTS idx_staff_workspace;
ALTER TABLE staff DROP COLUMN IF EXISTS workspace_id;
