DROP INDEX IF EXISTS idx_staff_employee_code;
ALTER TABLE staff DROP COLUMN IF EXISTS tax_file_status;
ALTER TABLE staff DROP COLUMN IF EXISTS employee_code;
