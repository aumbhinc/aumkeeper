-- A private link a pickup customer uses to check their order (#526).
-- Only a SHA-256 digest of the link's secret is stored. Issuing a new link
-- for an order replaces the digest, which retires the old link.
CREATE TABLE pickup_status_links (
    order_id bigint PRIMARY KEY REFERENCES orders(id) ON DELETE CASCADE,
    workspace_id bigint NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    token_digest bytea NOT NULL UNIQUE CHECK (octet_length(token_digest) = 32),
    issued_at timestamptz NOT NULL DEFAULT NOW(),
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    CHECK (expires_at > issued_at)
);
CREATE INDEX idx_pickup_status_links_workspace ON pickup_status_links(workspace_id);
