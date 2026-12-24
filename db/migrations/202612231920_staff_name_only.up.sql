-- #1396: staff can be saved with only a name. A blank email no longer
-- counts as taken, so several staff in one business can have none. The
-- new index is made before the old one is dropped, so a real email is
-- unique throughout.
CREATE UNIQUE INDEX IF NOT EXISTS idx_staff_workspace_email_set
    ON staff(workspace_id, email) WHERE email <> '';
DROP INDEX IF EXISTS idx_staff_workspace_email;

-- One-time form key: the unique email used to stop a double tap from
-- adding someone twice. NULL means no repeat check.
ALTER TABLE staff ADD COLUMN IF NOT EXISTS request_key TEXT;
CREATE UNIQUE INDEX IF NOT EXISTS idx_staff_request_key
    ON staff(workspace_id, request_key) WHERE request_key IS NOT NULL;
