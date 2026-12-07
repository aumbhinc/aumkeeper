ALTER TABLE workspaces
    DROP COLUMN IF EXISTS street_address,
    DROP COLUMN IF EXISTS city,
    DROP COLUMN IF EXISTS zip_code,
    DROP COLUMN IF EXISTS phone_number,
    DROP COLUMN IF EXISTS email,
    DROP COLUMN IF EXISTS invoice_terms_days,
    DROP COLUMN IF EXISTS updated_at;
