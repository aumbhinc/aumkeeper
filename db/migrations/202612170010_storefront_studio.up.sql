-- Store Studio (#921, #922): one validated theme per storefront.
-- The live theme is on storefronts and is what customers see. Edits go to a
-- separate draft row and never change the live store until the owner
-- publishes them (D05b, #932). The application validates every theme
-- (domain.StoreTheme); the checks here only bound shape and size.
ALTER TABLE storefronts
    ADD COLUMN theme jsonb NOT NULL DEFAULT '{}'::jsonb
        CHECK (jsonb_typeof(theme) = 'object' AND pg_column_size(theme) <= 16384);

CREATE TABLE storefront_studio_drafts (
    workspace_id bigint PRIMARY KEY REFERENCES storefronts(workspace_id) ON DELETE CASCADE,
    theme jsonb NOT NULL CHECK (jsonb_typeof(theme) = 'object' AND pg_column_size(theme) <= 16384),
    -- Revision guards against two editors (a person and Aum) overwriting
    -- each other: a save names the revision it started from.
    revision integer NOT NULL DEFAULT 1 CHECK (revision > 0),
    updated_by bigint REFERENCES users(id) ON DELETE SET NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);
