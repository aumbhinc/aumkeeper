-- Prices, costs and stock that imports changed stay as they are now.
DROP INDEX product_import_rows_updated_idx;
ALTER TABLE product_import_rows DROP CONSTRAINT product_import_rows_outcome_check;
UPDATE product_import_rows SET outcome = 'skipped', reason = 'Changed an existing product.'
    WHERE outcome IN ('updated', 'restored', 'kept');
ALTER TABLE product_import_rows ADD CONSTRAINT product_import_rows_outcome_check
    CHECK (outcome IN ('created', 'skipped', 'failed'));
ALTER TABLE product_import_rows DROP COLUMN change;
ALTER TABLE product_imports DROP COLUMN basis;
ALTER TABLE product_imports DROP COLUMN restored;
ALTER TABLE product_imports DROP COLUMN updated;
