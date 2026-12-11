-- Documents a business keeps on file for a customer, mostly wholesale:
-- resale (sales tax exemption) certificates, business licenses, EIN
-- letters, W-9s, credit applications. Uploaded by the business, or by the
-- customer through a request link.
CREATE TABLE IF NOT EXISTS customer_documents (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    customer_id BIGINT NOT NULL REFERENCES customers(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('resale_certificate', 'business_license', 'tax_id', 'w9', 'credit_application', 'other')),
    title TEXT NOT NULL DEFAULT '' CHECK (char_length(title) <= 120),
    -- Certificate or license number, the state that issued it, and when it
    -- runs out (NULL: does not expire).
    number TEXT NOT NULL DEFAULT '' CHECK (char_length(number) <= 60),
    issuing_state TEXT NOT NULL DEFAULT '' CHECK (char_length(issuing_state) <= 40),
    expires_on DATE,
    file_name TEXT NOT NULL DEFAULT '' CHECK (char_length(file_name) <= 160),
    content_type TEXT NOT NULL,
    data BYTEA NOT NULL CHECK (octet_length(data) BETWEEN 1 AND 10485760),
    size INTEGER NOT NULL,
    -- 'business' (uploaded in the app) or 'customer' (through a request link).
    source TEXT NOT NULL DEFAULT 'business' CHECK (source IN ('business', 'customer')),
    uploaded_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    verified_at TIMESTAMPTZ,
    verified_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_customer_documents_customer ON customer_documents (workspace_id, customer_id, id);

-- A link a business sends a customer to upload documents, without an
-- account. Only the hash of the token is kept.
CREATE TABLE IF NOT EXISTS customer_document_requests (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    customer_id BIGINT NOT NULL REFERENCES customers(id) ON DELETE CASCADE,
    token_hash BYTEA NOT NULL UNIQUE,
    kinds TEXT[] NOT NULL CHECK (cardinality(kinds) BETWEEN 1 AND 6),
    message TEXT NOT NULL DEFAULT '' CHECK (char_length(message) <= 500),
    expires_at TIMESTAMPTZ NOT NULL,
    created_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    cancelled_at TIMESTAMPTZ,
    last_upload_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_customer_document_requests_customer ON customer_document_requests (workspace_id, customer_id);
