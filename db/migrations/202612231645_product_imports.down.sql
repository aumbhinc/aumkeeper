-- Products already imported stay. Import history is lost.
DROP INDEX IF EXISTS idx_product_codes_upper_code;
DROP INDEX IF EXISTS idx_products_upper_sku;
DROP TABLE IF EXISTS product_import_rows;
DROP TABLE IF EXISTS product_imports;
