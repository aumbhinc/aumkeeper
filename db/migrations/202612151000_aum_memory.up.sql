-- Business memory for Aum (#642): objectives, preferences, decisions,
-- policies, projects and outcomes that a business wants Aum to remember.
-- Every row belongs to one workspace. user_id NULL means the memory is
-- shared with the whole business (only owners and admins write those);
-- user_id set means it is private to that person. Aum may only propose a
-- memory ('proposed'); a person confirms it before it is used. A correction
-- adds a new row that supersedes the old one, so provenance is kept until
-- the memory is forgotten, which deletes the whole chain. expires_at drives
-- retention: expired rows are purged.
CREATE TABLE aum_memories (
    id bigserial PRIMARY KEY,
    workspace_id bigint NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    user_id bigint REFERENCES users(id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('objective', 'preference', 'decision', 'policy', 'project', 'outcome')),
    content text NOT NULL CHECK (length(content) BETWEEN 1 AND 1000),
    source text NOT NULL CHECK (source IN ('person', 'aum')),
    source_ref text NOT NULL DEFAULT '' CHECK (length(source_ref) <= 200),
    created_by bigint REFERENCES users(id) ON DELETE SET NULL,
    status text NOT NULL DEFAULT 'active' CHECK (status IN ('proposed', 'active', 'superseded')),
    supersedes bigint REFERENCES aum_memories(id) ON DELETE SET NULL,
    expires_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_aum_memories_workspace ON aum_memories(workspace_id, status, created_at DESC);
CREATE INDEX idx_aum_memories_supersedes ON aum_memories(supersedes) WHERE supersedes IS NOT NULL;
CREATE INDEX idx_aum_memories_expiry ON aum_memories(expires_at) WHERE expires_at IS NOT NULL;
