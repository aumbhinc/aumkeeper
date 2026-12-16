ALTER TABLE workspaces DROP COLUMN IF EXISTS require_two_factor;
DROP TRIGGER IF EXISTS sessions_second_factor_pending ON sessions;
DROP FUNCTION IF EXISTS sessions_second_factor_pending();
ALTER TABLE sessions
    DROP COLUMN IF EXISTS second_factor_failures,
    DROP COLUMN IF EXISTS second_factor_pending;
DROP TABLE IF EXISTS user_recovery_codes;
DROP TABLE IF EXISTS user_two_factor;
