-- When the owner hid the dashboard's first-run guide (#50). NULL: not hidden.
ALTER TABLE workspaces ADD COLUMN IF NOT EXISTS first_run_dismissed_at TIMESTAMPTZ;
