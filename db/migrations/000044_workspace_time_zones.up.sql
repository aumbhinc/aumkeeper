-- An empty setting inherits the deployment's existing APP_TIMEZONE.
ALTER TABLE workspaces ADD COLUMN IF NOT EXISTS time_zone TEXT NOT NULL DEFAULT '';
