CREATE TABLE IF NOT EXISTS owner_decisions (
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    id TEXT NOT NULL CHECK (id <> ''),
    kind TEXT NOT NULL,
    summary TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','approved','rejected')),
    PRIMARY KEY (workspace_id, id)
);
CREATE TABLE IF NOT EXISTS owner_decision_audit (
    workspace_id BIGINT NOT NULL,
    decision_id TEXT NOT NULL,
    actor_id BIGINT NOT NULL,
    from_status TEXT NOT NULL CHECK (from_status = 'pending'),
    to_status TEXT NOT NULL CHECK (to_status IN ('approved','rejected')),
    reason TEXT NOT NULL CHECK (length(trim(reason)) > 0),
    decided_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (workspace_id, decision_id),
    FOREIGN KEY (workspace_id, decision_id) REFERENCES owner_decisions(workspace_id, id) ON DELETE CASCADE
);
