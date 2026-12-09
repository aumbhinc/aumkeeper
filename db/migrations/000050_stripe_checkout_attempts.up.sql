CREATE TABLE IF NOT EXISTS stripe_checkout_attempts (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL UNIQUE REFERENCES workspaces(id) ON DELETE CASCADE,
    price_id TEXT NOT NULL,
    quantity INTEGER NOT NULL CHECK (quantity BETWEEN 1 AND 500),
    expires_at TIMESTAMPTZ NOT NULL
);
