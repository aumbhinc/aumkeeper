-- One optional photo per customer (a person or the company's logo),
-- stored as a small JPEG. Kept apart from customers so listing customers
-- never loads image bytes.
CREATE TABLE IF NOT EXISTS customer_photos (
    customer_id BIGINT PRIMARY KEY REFERENCES customers(id) ON DELETE CASCADE,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    data BYTEA NOT NULL CHECK (octet_length(data) BETWEEN 1 AND 524288),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_customer_photos_workspace ON customer_photos(workspace_id);
