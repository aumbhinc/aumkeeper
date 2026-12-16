-- Verified owner invitation and claim for unclaimed prospect workspaces
-- (#869, parent #866). An AumKeeper administrator makes one invitation for
-- the owner's email; the system never emails it (the founder sends the
-- link). The owner claims it while signed in with that verified email, in
-- one transaction that adds them as the only owner. Only a SHA-256 hash of
-- the token is stored.
CREATE TABLE prospect_owner_invites (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    email TEXT NOT NULL CHECK (email <> '' AND email = lower(btrim(email))),
    token_hash BYTEA NOT NULL UNIQUE,
    expires_at TIMESTAMPTZ NOT NULL,
    created_by_admin TEXT NOT NULL CHECK (created_by_admin <> ''),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    claimed_at TIMESTAMPTZ,
    claimed_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    revoked_at TIMESTAMPTZ,
    CHECK (claimed_at IS NULL OR revoked_at IS NULL),
    CHECK (claimed_by IS NULL OR claimed_at IS NOT NULL)
);
-- At most one open invitation per business.
CREATE UNIQUE INDEX idx_prospect_owner_invites_open ON prospect_owner_invites(workspace_id)
    WHERE claimed_at IS NULL AND revoked_at IS NULL;
-- A business can be claimed once.
CREATE UNIQUE INDEX idx_prospect_owner_invites_claimed ON prospect_owner_invites(workspace_id)
    WHERE claimed_at IS NOT NULL;
