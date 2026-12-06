-- Customers of a workspace's business (people or companies it sells to).
CREATE TABLE IF NOT EXISTS customers (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,

    -- A customer is a person, a company, or both: the application requires
    -- a first and last name or a company name.
    first_name TEXT NOT NULL DEFAULT '',
    last_name TEXT NOT NULL DEFAULT '',
    company TEXT NOT NULL DEFAULT '',

    -- Email is optional; stored lower-cased and trimmed by the application.
    email TEXT NOT NULL DEFAULT '',
    phone_number TEXT NOT NULL DEFAULT '',

    street_address TEXT NOT NULL DEFAULT '',
    city TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL DEFAULT '',
    zip_code TEXT NOT NULL DEFAULT '',

    notes TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'active',

    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_customers_workspace
    ON customers(workspace_id, last_name, first_name, company);

-- An email address belongs to at most one customer per workspace.
CREATE UNIQUE INDEX IF NOT EXISTS idx_customers_workspace_email
    ON customers(workspace_id, email) WHERE email <> '';
