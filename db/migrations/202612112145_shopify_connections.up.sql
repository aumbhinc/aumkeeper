CREATE TABLE shopify_connections (
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    shop TEXT NOT NULL CHECK (shop ~ '^[a-z0-9][a-z0-9-]{0,62}\.myshopify\.com$'),
    encrypted_token BYTEA NOT NULL,
    PRIMARY KEY (workspace_id, shop)
);
CREATE TABLE shopify_product_snapshots (
    workspace_id BIGINT NOT NULL,
    shop TEXT NOT NULL,
    external_id TEXT NOT NULL,
    title TEXT NOT NULL,
    synced_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (workspace_id, shop, external_id),
    FOREIGN KEY (workspace_id, shop) REFERENCES shopify_connections(workspace_id, shop) ON DELETE CASCADE
);
