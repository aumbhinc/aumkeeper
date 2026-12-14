-- Drafts proposed by the command assistant (#569, #567). A draft is not a
-- business record: nothing in it counts until the owner confirms it, and
-- confirming posts the sale through the normal order path. version goes up
-- on every edit, so an approval is bound to the exact draft it saw.
-- client_token becomes the order's one-time key, so retries and double
-- taps can only ever place one order. 'posting' locks a draft against
-- edits while its sale is placed; a confirmation interrupted there resumes.
CREATE TABLE assistant_drafts (
    id bigserial PRIMARY KEY,
    workspace_id bigint NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    created_by bigint REFERENCES users(id) ON DELETE SET NULL,
    kind text NOT NULL CHECK (kind IN ('sale')),
    payload jsonb NOT NULL,
    version integer NOT NULL DEFAULT 1,
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'posting', 'posted', 'cancelled')),
    client_token text NOT NULL UNIQUE,
    order_id bigint REFERENCES orders(id) ON DELETE SET NULL,
    posted_by bigint REFERENCES users(id) ON DELETE SET NULL,
    posted_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_assistant_drafts_workspace ON assistant_drafts(workspace_id, status, created_at DESC);
