-- One row per shift: clock_out is NULL while the staff member is on the clock.
CREATE TABLE IF NOT EXISTS time_entries (
    id BIGSERIAL PRIMARY KEY,
    staff_id BIGINT NOT NULL REFERENCES staff(id) ON DELETE CASCADE,
    clock_in TIMESTAMPTZ NOT NULL,
    clock_out TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT time_entries_out_after_in CHECK (clock_out IS NULL OR clock_out >= clock_in)
);

-- At most one open shift per staff member.
CREATE UNIQUE INDEX IF NOT EXISTS idx_time_entries_one_open
    ON time_entries(staff_id) WHERE clock_out IS NULL;
CREATE INDEX IF NOT EXISTS idx_time_entries_staff_clock_in
    ON time_entries(staff_id, clock_in DESC);
CREATE INDEX IF NOT EXISTS idx_time_entries_clock_in
    ON time_entries(clock_in DESC);
