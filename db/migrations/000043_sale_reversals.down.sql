DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM sale_reversals) THEN
        RAISE EXCEPTION 'Cannot drop recorded sale reversals; retain the schema and repair forward';
    END IF;
END $$;
DROP TABLE sale_reversal_tenders;
DROP TABLE sale_reversal_items;
DROP TABLE sale_reversals;
