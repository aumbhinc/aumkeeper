-- Free forever, with the first month of Intelligent included (#730).
-- Every new workspace gets one complimentary month of Intelligent from the
-- moment it is created, then returns to Free unless the owner upgrades.
-- Grants are recorded here so the month is decided once, server-side.
--
-- Abuse safeguards: one grant per workspace, one per owner account, and one
-- per owner email address (kept as a SHA-256 hash, so deleting the account
-- and signing up again with the same address gets no second month). Rows
-- outlive the workspace and the user for the same reason.
CREATE TABLE IF NOT EXISTS entitlement_grants (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT REFERENCES workspaces(id) ON DELETE SET NULL,
    kind TEXT NOT NULL CHECK (kind IN ('intelligent_intro')),
    owner_user_id BIGINT REFERENCES users(id) ON DELETE SET NULL,
    owner_email_hash TEXT,
    starts_at TIMESTAMPTZ NOT NULL,
    ends_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (ends_at > starts_at)
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_entitlement_grants_workspace
    ON entitlement_grants (workspace_id, kind) WHERE workspace_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS uq_entitlement_grants_owner
    ON entitlement_grants (kind, owner_user_id) WHERE owner_user_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS uq_entitlement_grants_email
    ON entitlement_grants (kind, owner_email_hash) WHERE owner_email_hash IS NOT NULL;

-- One calendar month in UTC; a day the next month lacks becomes its last
-- day (31 January -> 28 or 29 February). domain.IntroEnds matches this.
CREATE OR REPLACE FUNCTION intelligent_intro_ends(start TIMESTAMPTZ) RETURNS TIMESTAMPTZ
    LANGUAGE sql IMMUTABLE AS
$$ SELECT ((start AT TIME ZONE 'UTC') + INTERVAL '1 month') AT TIME ZONE 'UTC' $$;

CREATE OR REPLACE FUNCTION entitlement_email_hash(email TEXT) RETURNS TEXT
    LANGUAGE sql IMMUTABLE AS
$$ SELECT encode(sha256(convert_to(lower(btrim(email)), 'UTF8')), 'hex') $$;

-- Granted in the same transaction that creates the workspace. A conflict
-- with any safeguard means no grant: the workspace starts on Free.
CREATE OR REPLACE FUNCTION grant_intelligent_intro() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    INSERT INTO entitlement_grants (workspace_id, kind, owner_user_id, owner_email_hash, starts_at, ends_at)
    SELECT NEW.id, 'intelligent_intro', NEW.created_by,
           (SELECT entitlement_email_hash(u.email) FROM users u WHERE u.id = NEW.created_by),
           NEW.created_at, intelligent_intro_ends(NEW.created_at)
    ON CONFLICT DO NOTHING;
    RETURN NEW;
END
$$;

DROP TRIGGER IF EXISTS workspaces_intelligent_intro ON workspaces;
CREATE TRIGGER workspaces_intelligent_intro
    AFTER INSERT ON workspaces
    FOR EACH ROW EXECUTE FUNCTION grant_intelligent_intro();

-- Existing workspaces: the month counts from when each was created, so
-- older ones are already past it and nothing changes for them. Oldest
-- first, so an owner's first workspace is the one that holds the grant.
INSERT INTO entitlement_grants (workspace_id, kind, owner_user_id, owner_email_hash, starts_at, ends_at)
SELECT w.id, 'intelligent_intro', w.created_by, entitlement_email_hash(u.email),
       w.created_at, intelligent_intro_ends(w.created_at)
FROM workspaces w
LEFT JOIN users u ON u.id = w.created_by
ORDER BY w.created_at, w.id
ON CONFLICT DO NOTHING;
