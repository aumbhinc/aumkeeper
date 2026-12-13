-- Export family and attribute data before reverting.
ALTER TABLE products DROP COLUMN family_id, DROP COLUMN variant,
    DROP COLUMN manufacturer, DROP COLUMN part_number, DROP COLUMN attributes;
DROP TABLE product_families;
