-- Manual operation for #156. Requires the approved target database name.
\set ON_ERROR_STOP on
\if :{?expected_database}
\else
DO $$ BEGIN RAISE EXCEPTION 'Set expected_database to the approved target database name'; END $$;
\endif

SET lock_timeout = '5s';
BEGIN;
SELECT set_config('aumkeeper.expected_purge_database', :'expected_database', true);

DO $$
BEGIN
    IF current_database() IS DISTINCT FROM current_setting('aumkeeper.expected_purge_database') THEN
        RAISE EXCEPTION 'Connected database does not match the approved target';
    END IF;
    IF to_regclass('public.schema_migrations') IS NULL THEN
        RAISE EXCEPTION 'Expected AumKeeper migration history is missing';
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM public.schema_migrations WHERE version = '000008_add_staff_ssn_last4'
    ) THEN
        RAISE EXCEPTION 'Staff SSN migration history is incomplete';
    END IF;
END $$;

LOCK TABLE public.staff IN ACCESS EXCLUSIVE MODE;
ALTER TABLE public.staff DROP COLUMN IF EXISTS ssn, DROP COLUMN IF EXISTS ssn_last4;

SELECT COUNT(*) AS staff_rows FROM public.staff;
SELECT COUNT(*) AS active_legacy_columns
FROM pg_catalog.pg_attribute
WHERE attrelid = 'public.staff'::regclass
  AND attnum > 0 AND NOT attisdropped AND attname IN ('ssn', 'ssn_last4');
COMMIT;

-- The column drop is logical. Rewrite the live relation to omit the old
-- column data from its new storage. This command runs outside a transaction.
VACUUM (FULL, ANALYZE) public.staff;
