DROP INDEX IF EXISTS idx_startup_plans_token;
ALTER TABLE startup_plans DROP COLUMN IF EXISTS client_token;
