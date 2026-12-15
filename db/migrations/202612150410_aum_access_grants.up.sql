-- Owner-granted access for a human specialist (#643). A grant names the
-- business, the specialist, the exact Aum tools they may run, the owner's
-- consent in words, and a window of at most 30 days. It is checked against
-- this table on every run, so revoking it or letting it expire stops the
-- next request. Grants are never edited: a change is a new grant. Nothing
-- here can reach platform administration; only tools that opt in can be
-- granted at all.
CREATE TABLE aum_access_grants (
    id bigserial PRIMARY KEY,
    workspace_id bigint NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    specialist_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    granted_by bigint REFERENCES users(id) ON DELETE SET NULL,
    tools text[] NOT NULL CHECK (cardinality(tools) BETWEEN 1 AND 32),
    consent text NOT NULL CHECK (length(consent) BETWEEN 10 AND 1000),
    starts_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    revoked_by bigint REFERENCES users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT NOW(),
    CHECK (expires_at > starts_at AND expires_at <= starts_at + interval '30 days'),
    CHECK (specialist_id IS DISTINCT FROM granted_by)
);
CREATE INDEX idx_aum_access_grants_live ON aum_access_grants(workspace_id, specialist_id) WHERE revoked_at IS NULL;

-- Who granted, revoked or used access, and when.
CREATE TABLE aum_access_events (
    id bigserial PRIMARY KEY,
    grant_id bigint NOT NULL REFERENCES aum_access_grants(id) ON DELETE CASCADE,
    workspace_id bigint NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    actor_id bigint REFERENCES users(id) ON DELETE SET NULL,
    event text NOT NULL CHECK (event IN ('granted', 'revoked', 'used')),
    tool text NOT NULL DEFAULT '',
    execution_id bigint REFERENCES aum_executions(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_aum_access_events_grant ON aum_access_events(grant_id, id);
