DROP INDEX IF EXISTS idx_staff_request_key;
ALTER TABLE staff DROP COLUMN IF EXISTS request_key;
-- The old index allows one blank email per business. If more staff have
-- none, this stops with an error and changes nothing: give them an email
-- first, or keep the new index. It never deletes or alters staff.
CREATE UNIQUE INDEX IF NOT EXISTS idx_staff_workspace_email ON staff(workspace_id, email);
DROP INDEX IF EXISTS idx_staff_workspace_email_set;
