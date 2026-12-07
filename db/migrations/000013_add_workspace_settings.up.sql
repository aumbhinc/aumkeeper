-- Business details printed on invoices, and the workspace's payment terms.
ALTER TABLE workspaces
    ADD COLUMN IF NOT EXISTS street_address     TEXT    NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS city               TEXT    NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS zip_code           TEXT    NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS phone_number       TEXT    NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS email              TEXT    NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS invoice_terms_days INTEGER NOT NULL DEFAULT 30
        CHECK (invoice_terms_days BETWEEN 0 AND 365);
