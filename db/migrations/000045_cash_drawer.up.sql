CREATE TABLE IF NOT EXISTS cash_drawer_days (
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    business_date DATE NOT NULL,
    opening_cents BIGINT NOT NULL CHECK (opening_cents >= 0),
    opened_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    opened_by TEXT NOT NULL,
    closed_at TIMESTAMPTZ,
    closed_by TEXT,
    close_token TEXT,
    close_record JSONB,
    PRIMARY KEY (workspace_id, business_date),
    CHECK ((closed_at IS NULL AND closed_by IS NULL AND close_token IS NULL AND close_record IS NULL)
        OR (closed_at IS NOT NULL AND closed_by IS NOT NULL AND close_token IS NOT NULL AND close_record IS NOT NULL))
);
CREATE TABLE IF NOT EXISTS cash_drawer_movements (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL,
    business_date DATE NOT NULL,
    token TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('paid_in', 'paid_out')),
    cents BIGINT NOT NULL CHECK (cents > 0),
    reason TEXT NOT NULL CHECK (char_length(trim(reason)) BETWEEN 1 AND 500),
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    recorded_by TEXT NOT NULL,
    UNIQUE (workspace_id, business_date, token),
    FOREIGN KEY (workspace_id, business_date)
        REFERENCES cash_drawer_days(workspace_id, business_date) ON DELETE CASCADE
);
CREATE OR REPLACE FUNCTION cash_drawer_preserve_audit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' AND current_setting('aumkeeper.delete_workspace', true) = OLD.workspace_id::text THEN
        RETURN OLD;
    END IF;
    IF TG_TABLE_NAME = 'cash_drawer_days' AND TG_OP = 'UPDATE' THEN
        IF OLD.closed_at IS NULL AND NEW.closed_at IS NOT NULL
           AND (OLD.workspace_id, OLD.business_date, OLD.opening_cents, OLD.opened_at, OLD.opened_by)
             = (NEW.workspace_id, NEW.business_date, NEW.opening_cents, NEW.opened_at, NEW.opened_by) THEN
            RETURN NEW;
        END IF;
    END IF;
    RAISE EXCEPTION 'Cash drawer audit records are immutable';
END $$;
DROP TRIGGER IF EXISTS cash_drawer_day_audit ON cash_drawer_days;
CREATE TRIGGER cash_drawer_day_audit BEFORE UPDATE OR DELETE ON cash_drawer_days
FOR EACH ROW EXECUTE FUNCTION cash_drawer_preserve_audit();
DROP TRIGGER IF EXISTS cash_drawer_movement_audit ON cash_drawer_movements;
CREATE TRIGGER cash_drawer_movement_audit BEFORE UPDATE OR DELETE ON cash_drawer_movements
FOR EACH ROW EXECUTE FUNCTION cash_drawer_preserve_audit();
