-- Every request Aum's executor turns away (#915): a person who is not a
-- member (or whose membership or grant ended), a role or plan that does
-- not allow the tool, or a tool that does not exist. Refused requests have
-- no execution row, so without this they left no trace. One row per
-- refusal, kept with the business that was asked; the input is not stored.
CREATE TABLE aum_refusals (
    id bigserial PRIMARY KEY,
    workspace_id bigint NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    user_id bigint REFERENCES users(id) ON DELETE SET NULL,
    action text NOT NULL CHECK (action IN ('run', 'cancel')),
    tool text NOT NULL DEFAULT '' CHECK (length(tool) <= 64),
    reason text NOT NULL CHECK (reason IN ('denied', 'unknown_tool')),
    created_at timestamptz NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_aum_refusals_workspace ON aum_refusals(workspace_id, created_at DESC);
