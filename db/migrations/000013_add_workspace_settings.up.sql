-- Business details printed on invoices, and the workspace's payment terms.
ALTER TABLE workspaces
    ADD COLUMN street_address     TEXT    NOT NULL DEFAULT '',
    ADD COLUMN city               TEXT    NOT NULL DEFAULT '',
    ADD COLUMN zip_code           TEXT    NOT NULL DEFAULT '',
    ADD COLUMN phone_number       TEXT    NOT NULL DEFAULT '',
    ADD COLUMN email              TEXT    NOT NULL DEFAULT '',
    ADD COLUMN invoice_terms_days INTEGER NOT NULL DEFAULT 30
        CHECK (invoice_terms_days BETWEEN 0 AND 365),
    ADD COLUMN updated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW();
