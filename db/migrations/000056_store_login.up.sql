-- Store login: a shared device in the store where staff sign in with a
-- 4-digit PIN to see their own My Day.
--
-- pin_lookup is HMAC-SHA256(STORE_PIN_KEY, workspace_id:pin), so PINs are
-- unique within a business and a database copy alone does not reveal them.
ALTER TABLE staff ADD COLUMN IF NOT EXISTS pin_lookup BYTEA;
ALTER TABLE staff ADD COLUMN IF NOT EXISTS pin_set_at TIMESTAMPTZ;
CREATE UNIQUE INDEX IF NOT EXISTS idx_staff_workspace_pin
    ON staff(workspace_id, pin_lookup) WHERE pin_lookup IS NOT NULL;

-- A browser an owner or admin set up as a store login screen.
CREATE TABLE IF NOT EXISTS store_devices (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    token_hash BYTEA NOT NULL UNIQUE,
    name TEXT NOT NULL CHECK (char_length(name) BETWEEN 1 AND 60),
    created_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_used_at TIMESTAMPTZ,
    revoked_at TIMESTAMPTZ,
    -- Wrong PINs in a row; the device pauses PIN entry after too many.
    failed_pins INT NOT NULL DEFAULT 0,
    locked_until TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_store_devices_workspace ON store_devices(workspace_id);

-- One staff member signed in on a store device. expires_at slides forward
-- while they use it (signs out when idle); ends_at is a hard limit.
CREATE TABLE IF NOT EXISTS store_sessions (
    id BIGSERIAL PRIMARY KEY,
    device_id BIGINT NOT NULL REFERENCES store_devices(id) ON DELETE CASCADE,
    staff_id BIGINT NOT NULL REFERENCES staff(id) ON DELETE CASCADE,
    token_hash BYTEA NOT NULL UNIQUE,
    expires_at TIMESTAMPTZ NOT NULL,
    ends_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_store_sessions_device ON store_sessions(device_id);
