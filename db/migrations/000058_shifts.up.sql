-- Scheduled shifts: who works when. Owners and admins draft them and
-- publish a week; staff see published shifts.
CREATE TABLE IF NOT EXISTS shifts (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    staff_id BIGINT NOT NULL REFERENCES staff(id) ON DELETE CASCADE,
    starts_at TIMESTAMPTZ NOT NULL,
    ends_at TIMESTAMPTZ NOT NULL,
    position TEXT NOT NULL DEFAULT '' CHECK (char_length(position) <= 60),
    notes TEXT NOT NULL DEFAULT '' CHECK (char_length(notes) <= 300),
    published_at TIMESTAMPTZ,
    created_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT shifts_end_after_start CHECK (ends_at > starts_at AND ends_at - starts_at <= INTERVAL '24 hours')
);
CREATE INDEX IF NOT EXISTS idx_shifts_workspace_start ON shifts (workspace_id, starts_at);
CREATE INDEX IF NOT EXISTS idx_shifts_staff_start ON shifts (staff_id, starts_at);
