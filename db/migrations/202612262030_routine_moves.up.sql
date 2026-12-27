-- Suggested times an owner or admin applied with one tap (#1429), kept so
-- the tap can be undone. Only a routine's time of day changes; a rule's or
-- safety's routine is never moved.
CREATE TABLE routine_move_batches (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    -- The Monday of the published week the times were suggested for.
    week DATE NOT NULL,
    created_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    undone_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    undone_at TIMESTAMPTZ
);
CREATE INDEX idx_routine_move_batches_ws ON routine_move_batches(workspace_id, created_at DESC);

CREATE TABLE routine_moves (
    batch_id BIGINT NOT NULL REFERENCES routine_move_batches(id) ON DELETE CASCADE,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    routine_id BIGINT NOT NULL REFERENCES routines(id) ON DELETE CASCADE,
    from_cadence TEXT NOT NULL CHECK (char_length(from_cadence) <= 120),
    to_cadence TEXT NOT NULL CHECK (char_length(to_cadence) <= 120),
    PRIMARY KEY (batch_id, routine_id)
);
CREATE INDEX idx_routine_moves_routine ON routine_moves(routine_id);
