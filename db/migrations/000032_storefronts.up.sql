-- Storefronts are private until explicitly enabled by a merchant.
CREATE TABLE IF NOT EXISTS storefronts (
 workspace_id BIGINT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
 slug TEXT NOT NULL UNIQUE CHECK (slug ~ '^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$'),
 display_name TEXT NOT NULL CHECK (length(trim(display_name)) BETWEEN 1 AND 120),
 description TEXT NOT NULL DEFAULT '' CHECK (length(description) <= 2000),
 contact_email TEXT NOT NULL DEFAULT '' CHECK (length(contact_email) <= 254),
 enabled BOOLEAN NOT NULL DEFAULT FALSE,
 updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 CHECK (slug NOT IN ('www','api','admin','app','mail','auth','support','shop','dashboard','static','assets'))
);
