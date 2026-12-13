-- A record of every customer merge (#437): who merged which record into
-- which, what the merged record said, and what moved. It also lets a
-- repeated merge request answer "already merged" instead of failing.
CREATE TABLE customer_merges (
    id bigserial PRIMARY KEY,
    workspace_id bigint NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    kept_customer_id bigint NOT NULL REFERENCES customers(id) ON DELETE CASCADE,
    merged_customer_id bigint NOT NULL,
    merged_name text NOT NULL DEFAULT '',
    merged_email text NOT NULL DEFAULT '',
    merged_phone text NOT NULL DEFAULT '',
    orders_moved integer NOT NULL DEFAULT 0,
    documents_moved integer NOT NULL DEFAULT 0,
    merged_by bigint REFERENCES users(id) ON DELETE SET NULL,
    merged_at timestamptz NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, merged_customer_id)
);
CREATE INDEX idx_customer_merges_kept ON customer_merges(workspace_id, kept_customer_id);
