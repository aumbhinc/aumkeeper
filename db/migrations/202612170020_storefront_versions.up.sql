-- Published storefront looks (#933). Every publish of a Studio draft and
-- every rollback adds a version; storefronts.theme is always a copy of the
-- newest one. Versions are never edited, so a rollback is a new version.
CREATE TABLE storefront_versions (
    id bigserial PRIMARY KEY,
    workspace_id bigint NOT NULL REFERENCES storefronts(workspace_id) ON DELETE CASCADE,
    version integer NOT NULL CHECK (version > 0),
    theme jsonb NOT NULL CHECK (jsonb_typeof(theme) = 'object' AND pg_column_size(theme) <= 16384),
    source text NOT NULL CHECK (source IN ('draft', 'rollback')),
    -- For a rollback, the version it restored.
    restored_from integer CHECK (restored_from IS NULL OR restored_from > 0),
    published_by bigint REFERENCES users(id) ON DELETE SET NULL,
    published_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (workspace_id, version),
    CHECK ((source = 'rollback') = (restored_from IS NOT NULL))
);
