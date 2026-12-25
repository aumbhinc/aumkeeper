-- Routines, part 2 (#1405): why each one exists, what it takes, and which
-- place's rules and equipment a set was fitted to.
ALTER TABLE routines ADD COLUMN basis TEXT NOT NULL DEFAULT 'advice' CHECK (basis IN ('law', 'standard', 'safety', 'advice'));
ALTER TABLE routines ADD COLUMN minutes INTEGER NOT NULL DEFAULT 0 CHECK (minutes BETWEEN 0 AND 1440);
ALTER TABLE routines ADD COLUMN away BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE routines ADD COLUMN people SMALLINT NOT NULL DEFAULT 1 CHECK (people BETWEEN 1 AND 10);
ALTER TABLE routines ADD COLUMN qualified TEXT NOT NULL DEFAULT '';
ALTER TABLE routine_rounds ADD COLUMN basis TEXT NOT NULL DEFAULT 'advice' CHECK (basis IN ('law', 'standard', 'safety', 'advice'));
ALTER TABLE routine_rounds ADD COLUMN qualified TEXT NOT NULL DEFAULT '';
ALTER TABLE routine_settings ADD COLUMN jurisdictions TEXT[] NOT NULL DEFAULT '{}' CHECK (cardinality(jurisdictions) <= 5);
ALTER TABLE routine_settings ADD COLUMN features TEXT[] NOT NULL DEFAULT '{}' CHECK (cardinality(features) <= 40);
-- The set the owner prepared last, to say what is missing from it.
ALTER TABLE routine_settings ADD COLUMN package TEXT NOT NULL DEFAULT '';
-- The place, equipment and night crew that set was prepared for.
ALTER TABLE routine_settings ADD COLUMN prepared JSONB;
-- The business day the owner's daily summary last went out.
ALTER TABLE routine_settings ADD COLUMN last_summary_on DATE;
-- Whoever reports an emergency may always open its steps, on shift or not.
ALTER TABLE routine_rounds ADD COLUMN reported_by BIGINT REFERENCES users(id) ON DELETE SET NULL;
-- People who sign in with a PIN have no user account.
ALTER TABLE routine_rounds ADD COLUMN reported_by_staff BIGINT REFERENCES staff(id) ON DELETE SET NULL;
CREATE INDEX idx_routine_rounds_reported_staff ON routine_rounds(reported_by_staff) WHERE reported_by_staff IS NOT NULL;
CREATE INDEX idx_routine_rounds_reported ON routine_rounds(reported_by) WHERE reported_by IS NOT NULL;
-- A second tap leads to the same round.
ALTER TABLE routine_reports ADD COLUMN round_id BIGINT REFERENCES routine_rounds(id) ON DELETE CASCADE;
CREATE INDEX idx_routine_reports_round ON routine_reports(round_id) WHERE round_id IS NOT NULL;
-- The daily summary counts what fell due yesterday, done or not.
CREATE INDEX idx_routine_rounds_due ON routine_rounds(workspace_id, due_at);
-- When managers were told of a critical event somebody reported.
ALTER TABLE routine_rounds ADD COLUMN told_at TIMESTAMPTZ;
CREATE INDEX idx_routine_rounds_tell ON routine_rounds(workspace_id, occurs_at) WHERE told_at IS NULL;
