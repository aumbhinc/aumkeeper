-- Owner claim invitations for unclaimed prospect workspaces (#869).
-- Only the SHA-256 of the emailed token is stored. At most one open claim
-- per workspace. The claim itself runs in one transaction in the app.
CREATE TABLE ownership_claims (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    email TEXT NOT NULL CHECK (email = lower(email) AND email <> ''),
    token_hash BYTEA NOT NULL UNIQUE CHECK (length(token_hash) = 32),
    created_by_admin_email TEXT NOT NULL CHECK (created_by_admin_email <> ''),
    expires_at TIMESTAMPTZ NOT NULL,
    accepted_at TIMESTAMPTZ,
    accepted_user_id BIGINT REFERENCES users(id),
    revoked_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (accepted_at IS NULL OR revoked_at IS NULL)
);
CREATE UNIQUE INDEX ownership_claims_one_open
    ON ownership_claims (workspace_id) WHERE accepted_at IS NULL AND revoked_at IS NULL;
