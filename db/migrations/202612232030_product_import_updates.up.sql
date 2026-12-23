-- #1414: an import can also change prices, costs and stock of products that
-- are already in the catalog, and undo that.
ALTER TABLE product_imports ADD COLUMN updated INTEGER NOT NULL DEFAULT 0;
ALTER TABLE product_imports ADD COLUMN restored INTEGER NOT NULL DEFAULT 0;
-- The changes the owner approved, with the values they were shown (gzip).
ALTER TABLE product_imports ADD COLUMN basis BYTEA;
-- What an updated row changed: old and new values.
ALTER TABLE product_import_rows ADD COLUMN change JSONB;
ALTER TABLE product_import_rows DROP CONSTRAINT product_import_rows_outcome_check;
ALTER TABLE product_import_rows ADD CONSTRAINT product_import_rows_outcome_check
    CHECK (outcome IN ('created', 'skipped', 'failed', 'updated', 'restored', 'kept'));
-- An undo takes the updated rows one by one.
CREATE INDEX product_import_rows_updated_idx ON product_import_rows (import_id, position) WHERE outcome = 'updated';
