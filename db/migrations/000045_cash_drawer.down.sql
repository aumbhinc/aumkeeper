DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM cash_drawer_days) THEN
        RAISE EXCEPTION 'Cannot drop cash drawer audit records; retain the schema and repair forward';
    END IF;
END $$;
DROP TABLE IF EXISTS cash_drawer_movements;
DROP TABLE IF EXISTS cash_drawer_days;
DROP FUNCTION IF EXISTS cash_drawer_preserve_audit();
