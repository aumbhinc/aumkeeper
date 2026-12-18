-- Shop owners' own domains (#1053, epic #1061). A hostname belongs to one
-- workspace at a time: removed rows are kept for history and free the name.
CREATE TABLE storefront_domains (
    id bigserial PRIMARY KEY,
    workspace_id bigint NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    hostname text NOT NULL CHECK (hostname = lower(hostname) AND length(hostname) BETWEEN 3 AND 253 AND position('.' IN hostname) > 0),
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'verified', 'active', 'failed', 'removed')),
    verify_token text NOT NULL CHECK (length(verify_token) BETWEEN 1 AND 255),
    fly_cert_id text NOT NULL DEFAULT '',
    last_error text NOT NULL DEFAULT '' CHECK (length(last_error) <= 2000),
    last_checked_at timestamptz,
    activated_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX storefront_domains_hostname_live ON storefront_domains (hostname) WHERE status <> 'removed';
CREATE INDEX storefront_domains_workspace ON storefront_domains (workspace_id, id);
CREATE INDEX storefront_domains_due ON storefront_domains (status, last_checked_at) WHERE status IN ('pending', 'verified', 'active');
