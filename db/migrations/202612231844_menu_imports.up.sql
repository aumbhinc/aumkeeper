-- #1103: a menu (web page, PDF or photo) is read into a product import that
-- the owner checks like any other. The PDF or photo itself is never stored.
ALTER TABLE product_imports
    ADD COLUMN kind TEXT NOT NULL DEFAULT 'file' CHECK (kind IN ('file', 'menu')),
    -- How it was read, or why it couldn't be, in the owner's words.
    ADD COLUMN note TEXT NOT NULL DEFAULT '',
    -- The person who uploaded it said they may use the menu's descriptions.
    ADD COLUMN wording_allowed BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE product_imports DROP CONSTRAINT product_imports_status_check;
ALTER TABLE product_imports ADD CONSTRAINT product_imports_status_check
    CHECK (status IN ('reading', 'unread', 'draft', 'queued', 'running', 'done', 'failed', 'undoing', 'undone'));
-- One menu is read at a time in a business, so a second tap reads nothing.
CREATE UNIQUE INDEX product_imports_reading ON product_imports(workspace_id) WHERE status = 'reading';
