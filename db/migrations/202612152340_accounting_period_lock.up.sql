-- Books 17 (#587): closing the books. One lock date per business: no
-- journal dated on or before it can post (enforced in accounting.PostEntry).
-- The lock moves only through accounting.CloseBooks and ReopenBooks, each of
-- which writes an event row in the same transaction, so who moved it, when,
-- from where and why is never lost. No row means nothing is closed.
CREATE TABLE accounting_period_locks (
    workspace_id BIGINT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
    closed_through DATE NOT NULL,
    updated_by BIGINT,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE accounting_period_lock_events (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    action TEXT NOT NULL CHECK (action IN ('close', 'reopen')),
    previous_through DATE,
    new_through DATE,
    reason TEXT NOT NULL DEFAULT '',
    actor_user_id BIGINT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX accounting_period_lock_events_workspace_idx ON accounting_period_lock_events (workspace_id, id);
