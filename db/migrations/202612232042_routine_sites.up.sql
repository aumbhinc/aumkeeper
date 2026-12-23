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
-- The business day the owner's daily summary last went out.
ALTER TABLE routine_settings ADD COLUMN last_summary_on DATE;
