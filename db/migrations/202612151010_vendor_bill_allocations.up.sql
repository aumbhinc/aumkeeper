-- Books 09 (#580): which bill each vendor payment, vendor credit and
-- payment reversal applies to, and for how much. What is still owed on a
-- bill is its credit to accounts payable minus these rows. journal_id is
-- the payment, credit or reversal journal; both journals belong to the
-- row's own business. Rows are written with their journal and never
-- changed; they go when the business and its journals are deleted.
CREATE TABLE accounting_bill_allocations (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    bill_journal_id BIGINT NOT NULL,
    journal_id BIGINT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('payment', 'credit', 'reversal')),
    -- Positive lowers what is owed; a reversal is negative and raises it.
    cents BIGINT NOT NULL CHECK (cents <> 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK ((kind = 'reversal') = (cents < 0)),
    CHECK (bill_journal_id <> journal_id),
    UNIQUE (workspace_id, journal_id, bill_journal_id),
    FOREIGN KEY (workspace_id, bill_journal_id) REFERENCES accounting_journals(workspace_id, id) ON DELETE CASCADE,
    FOREIGN KEY (workspace_id, journal_id) REFERENCES accounting_journals(workspace_id, id) ON DELETE CASCADE
);
CREATE INDEX accounting_bill_allocations_bill_idx ON accounting_bill_allocations(workspace_id, bill_journal_id);

CREATE FUNCTION accounting_guard_bill_allocation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'Bill allocations are immutable';
END $$;
CREATE TRIGGER accounting_bill_allocation_guard BEFORE UPDATE ON accounting_bill_allocations
    FOR EACH ROW EXECUTE FUNCTION accounting_guard_bill_allocation();

-- Bills settled in full before this table existed ("bill-paid:<key>"
-- pays "receipt:<key>") count as paid.
INSERT INTO accounting_bill_allocations (workspace_id, bill_journal_id, journal_id, kind, cents)
SELECT p.workspace_id, b.id, p.id, 'payment', SUM(l.debit_cents)
FROM accounting_journals p
JOIN accounting_journals b ON b.workspace_id = p.workspace_id AND b.posted
    AND b.source_key = 'receipt:' || substr(p.source_key, 11)
JOIN accounting_accounts a ON a.workspace_id = p.workspace_id AND a.code = '2100'
JOIN accounting_lines l ON l.workspace_id = p.workspace_id AND l.journal_id = p.id
    AND l.account_id = a.id AND l.debit_cents > 0
WHERE p.posted AND p.source_key LIKE 'bill-paid:%'
GROUP BY p.workspace_id, b.id, p.id;
