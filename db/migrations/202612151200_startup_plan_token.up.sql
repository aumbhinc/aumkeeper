-- Saving a business plan as tasks (#413): the confirmation form carries a
-- one-time key, so a retried or double-clicked confirmation finds the plan
-- it already made instead of creating the tasks twice.
ALTER TABLE startup_plans ADD COLUMN IF NOT EXISTS client_token TEXT NOT NULL DEFAULT ''
    CHECK (char_length(client_token) <= 64);
CREATE UNIQUE INDEX IF NOT EXISTS idx_startup_plans_token ON startup_plans(workspace_id, client_token) WHERE client_token <> '';
