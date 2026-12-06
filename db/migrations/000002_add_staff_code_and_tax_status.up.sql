-- Fields the application writes that 000001 did not create.
ALTER TABLE staff ADD COLUMN IF NOT EXISTS employee_code TEXT;
ALTER TABLE staff ADD COLUMN IF NOT EXISTS tax_file_status TEXT NOT NULL DEFAULT 'not_filed';
CREATE UNIQUE INDEX IF NOT EXISTS idx_staff_employee_code ON staff(employee_code);
