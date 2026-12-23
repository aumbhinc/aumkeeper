DROP INDEX IF EXISTS product_imports_reading;
DELETE FROM product_imports WHERE status IN ('reading', 'unread');
ALTER TABLE product_imports DROP CONSTRAINT product_imports_status_check;
ALTER TABLE product_imports ADD CONSTRAINT product_imports_status_check
    CHECK (status IN ('draft', 'queued', 'running', 'done', 'failed', 'undoing', 'undone'));
ALTER TABLE product_imports DROP COLUMN wording_allowed, DROP COLUMN note, DROP COLUMN kind;
