DROP TABLE IF EXISTS supplier_contacts;
ALTER TABLE suppliers
    DROP COLUMN IF EXISTS kind,
    DROP COLUMN IF EXISTS address,
    DROP COLUMN IF EXISTS website,
    DROP COLUMN IF EXISTS account_number;
