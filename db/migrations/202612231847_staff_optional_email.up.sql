-- #1399: a staff member can be saved with only a name, so many records in
-- one business may have no email (''). An email that is given stays unique.
-- The last line undoes the placeholders the down migration writes.
DROP INDEX IF EXISTS idx_staff_workspace_email;
CREATE UNIQUE INDEX IF NOT EXISTS idx_staff_workspace_email
    ON staff(workspace_id, email) WHERE email <> '';
UPDATE staff SET email = '' WHERE email = 'no-email-' || id || '@staff.invalid';
