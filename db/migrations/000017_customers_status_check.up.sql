-- A customer is either active (can get new orders) or inactive.
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint WHERE conname = 'customers_status_check'
    ) THEN
        ALTER TABLE customers
            ADD CONSTRAINT customers_status_check CHECK (status IN ('active', 'inactive'));
    END IF;
END $$;
