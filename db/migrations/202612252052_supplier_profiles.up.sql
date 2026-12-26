-- Supplier profiles (#1731): what kind of supplier it is, where to find it,
-- the business's own account number with it, and any number of contacts.
-- Additive only, so the release before this one keeps working: it never
-- names the new columns, and each has a default.

-- Every supplier so far was added to buy stock from.
ALTER TABLE suppliers
    ADD COLUMN kind TEXT NOT NULL DEFAULT 'inventory'
        CONSTRAINT suppliers_kind_check CHECK (kind IN ('inventory', 'non_inventory', 'both')),
    ADD COLUMN address TEXT NOT NULL DEFAULT ''
        CONSTRAINT suppliers_address_check CHECK (char_length(address) <= 300),
    ADD COLUMN website TEXT NOT NULL DEFAULT ''
        CONSTRAINT suppliers_website_check CHECK (char_length(website) <= 200),
    -- The number the supplier knows the business by. Not a bank account.
    ADD COLUMN account_number TEXT NOT NULL DEFAULT ''
        CONSTRAINT suppliers_account_number_check CHECK (char_length(account_number) <= 80);

-- Other people to call at a supplier. The main contact stays on suppliers.
CREATE TABLE supplier_contacts (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL,
    supplier_id BIGINT NOT NULL,
    name TEXT NOT NULL CHECK (char_length(btrim(name)) BETWEEN 1 AND 120),
    role TEXT NOT NULL DEFAULT '' CHECK (char_length(role) <= 60),
    phone TEXT NOT NULL DEFAULT '' CHECK (char_length(phone) <= 40),
    email TEXT NOT NULL DEFAULT '' CHECK (char_length(email) <= 254),
    notes TEXT NOT NULL DEFAULT '' CHECK (char_length(notes) <= 500),
    -- A one-time key from the form: adding twice makes one contact.
    request_key TEXT NOT NULL CHECK (char_length(request_key) BETWEEN 16 AND 64),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, id),
    UNIQUE (workspace_id, request_key),
    FOREIGN KEY (workspace_id, supplier_id) REFERENCES suppliers(workspace_id, id) ON DELETE CASCADE
);
CREATE INDEX supplier_contacts_supplier ON supplier_contacts(workspace_id, supplier_id);
