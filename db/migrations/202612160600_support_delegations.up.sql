-- Scoped, revocable AumKeeper support access to a claimed business (#870).
-- Only the owner grants it; it expires on its own; at most one is active
-- (not revoked) per workspace. It never covers publishing, selling prices,
-- the storefront switch or orders.
CREATE TABLE support_delegations (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    scopes TEXT[] NOT NULL CHECK (cardinality(scopes) > 0 AND scopes <@ ARRAY['info','catalog']),
    granted_by_user_id BIGINT NOT NULL REFERENCES users(id),
    granted_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ,
    revoked_by_user_id BIGINT REFERENCES users(id),
    CHECK (expires_at > granted_at)
);
CREATE UNIQUE INDEX support_delegations_one_active ON support_delegations (workspace_id) WHERE revoked_at IS NULL;
