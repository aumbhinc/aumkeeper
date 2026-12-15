-- #546: the drawer days whose opening float was reconciled with ledger
-- cash. Days opened before this shipped are absent, so their history is
-- never used as the till baseline. Kept apart from cash_drawer_days,
-- whose rows are immutable audit records.
CREATE TABLE IF NOT EXISTS cash_drawer_ledger_days (
    workspace_id BIGINT NOT NULL,
    business_date DATE NOT NULL,
    PRIMARY KEY (workspace_id, business_date),
    FOREIGN KEY (workspace_id, business_date)
        REFERENCES cash_drawer_days(workspace_id, business_date) ON DELETE CASCADE
);
