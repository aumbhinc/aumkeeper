-- Open hours and scheduling rules (#1822). A business without a row is not
-- checked against any, so nothing changes until it saves its hours.
--
-- days is seven entries, Monday first, checked in internal/domain
-- (OpenHours): {"open": minutes, "close": minutes, "people": n} or
-- {"closed": true, ...}. 0 in the other columns leaves that rule out.
CREATE TABLE schedule_rules (
    workspace_id BIGINT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
    days JSONB NOT NULL CHECK (jsonb_typeof(days) = 'array' AND jsonb_array_length(days) = 7),
    rest_hours SMALLINT NOT NULL DEFAULT 0 CHECK (rest_hours BETWEEN 0 AND 24),
    daily_hours SMALLINT NOT NULL DEFAULT 0 CHECK (daily_hours BETWEEN 0 AND 24),
    notice_days SMALLINT NOT NULL DEFAULT 0 CHECK (notice_days BETWEEN 0 AND 60),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
