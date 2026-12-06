-- Invitations to join a workspace. Only a SHA-256 hash of the token in
-- the emailed link is stored.
CREATE TABLE IF NOT EXISTS invitations (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    email TEXT NOT NULL,
    role TEXT NOT NULL CHECK (role IN ('admin', 'member')),
    invited_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    token_hash BYTEA NOT NULL UNIQUE,
    expires_at TIMESTAMPTZ NOT NULL,
    accepted_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_invitations_workspace ON invitations(workspace_id, created_at DESC);
-- At most one open invitation per email per workspace.
CREATE UNIQUE INDEX IF NOT EXISTS idx_invitations_open
    ON invitations(workspace_id, email) WHERE accepted_at IS NULL;
