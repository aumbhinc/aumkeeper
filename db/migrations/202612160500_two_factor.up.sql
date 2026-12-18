-- Two-factor sign-in (#468, part 1): an authenticator app code after the
-- email link, recovery codes, and an owner setting that requires it for
-- the business's owner and admins.

-- One authenticator per person. enabled_at is NULL while setup waits for
-- the first code. last_step is the newest 30-second step accepted, so a
-- code is never accepted twice. The secret has to be readable to check a
-- code; it gets the same protection as the rest of the database.
CREATE TABLE IF NOT EXISTS user_two_factor (
    user_id BIGINT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    secret BYTEA NOT NULL,
    enabled_at TIMESTAMPTZ,
    last_step BIGINT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Single-use recovery codes. Only a SHA-256 hash of each code is stored.
CREATE TABLE IF NOT EXISTS user_recovery_codes (
    id BIGSERIAL PRIMARY KEY,
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    code_hash BYTEA NOT NULL,
    used_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (user_id, code_hash)
);

-- A session for someone with two-factor on starts pending: it reaches no
-- business page until a code is entered. second_factor_failures counts
-- wrong codes on this session; too many end it.
ALTER TABLE sessions
    ADD COLUMN IF NOT EXISTS second_factor_pending BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS second_factor_failures INT NOT NULL DEFAULT 0;

-- Set pending in the database, so every way a session is created (email
-- link, invitation, anything added later) gets the check.
CREATE OR REPLACE FUNCTION sessions_second_factor_pending() RETURNS trigger AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM user_two_factor
               WHERE user_id = NEW.user_id AND enabled_at IS NOT NULL) THEN
        NEW.second_factor_pending := TRUE;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS sessions_second_factor_pending ON sessions;
CREATE TRIGGER sessions_second_factor_pending
    BEFORE INSERT ON sessions
    FOR EACH ROW EXECUTE FUNCTION sessions_second_factor_pending();

-- The owner can require two-factor for the business's owner and admins.
ALTER TABLE workspaces
    ADD COLUMN IF NOT EXISTS require_two_factor BOOLEAN NOT NULL DEFAULT FALSE;
