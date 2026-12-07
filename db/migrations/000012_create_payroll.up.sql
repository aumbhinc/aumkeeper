-- Pay runs: a snapshot of gross pay for whole weeks (Monday to Sunday).
-- Amounts are gross; no tax is withheld here.
CREATE TABLE IF NOT EXISTS payroll_runs (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    period_start DATE NOT NULL,
    period_end DATE NOT NULL CHECK (period_end > period_start),
    status TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'paid')),
    paid_on DATE,
    total_gross NUMERIC(14,2) NOT NULL CHECK (total_gross >= 0),
    created_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK ((status = 'paid') = (paid_on IS NOT NULL))
);
-- One pay run per period start (delete a draft to redo it).
CREATE UNIQUE INDEX IF NOT EXISTS idx_payroll_runs_period ON payroll_runs(workspace_id, period_start);

CREATE TABLE IF NOT EXISTS payroll_lines (
    id BIGSERIAL PRIMARY KEY,
    run_id BIGINT NOT NULL REFERENCES payroll_runs(id) ON DELETE CASCADE,
    staff_id BIGINT REFERENCES staff(id) ON DELETE SET NULL,
    name TEXT NOT NULL,
    pay_type TEXT NOT NULL CHECK (pay_type IN ('hourly', 'salaried')),
    -- Hourly rate, or the weekly amount for salaried staff.
    rate NUMERIC(12,2) NOT NULL CHECK (rate >= 0),
    regular_hours NUMERIC(8,2) NOT NULL CHECK (regular_hours >= 0),
    overtime_hours NUMERIC(8,2) NOT NULL CHECK (overtime_hours >= 0),
    gross NUMERIC(14,2) NOT NULL CHECK (gross >= 0),
    note TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_payroll_lines_run ON payroll_lines(run_id);
