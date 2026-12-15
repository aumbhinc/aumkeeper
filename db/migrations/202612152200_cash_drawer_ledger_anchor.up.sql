-- #546: marks drawer days whose opening float was reconciled with ledger
-- cash. Days opened before this shipped stay false, so their history is
-- never used as the till baseline.
ALTER TABLE cash_drawer_days ADD COLUMN IF NOT EXISTS ledger_anchor BOOLEAN NOT NULL DEFAULT FALSE;
