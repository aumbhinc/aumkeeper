-- The old index allows one blank email per business, so blank emails get a
-- placeholder that can't receive mail. Going up again removes it.
UPDATE staff SET email = 'no-email-' || id || '@staff.invalid' WHERE email = '';
DROP INDEX IF EXISTS idx_staff_workspace_email;
CREATE UNIQUE INDEX IF NOT EXISTS idx_staff_workspace_email ON staff(workspace_id, email);
