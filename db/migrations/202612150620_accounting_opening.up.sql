-- Books 02 (#579): a business's opening balances, prepared as a draft and
-- posted once, on the owner's approval, as the "opening-balances" journal.
-- One draft per business; version goes up on every save so an approval is
-- bound to the balances the owner saw. journal_id records what was posted
-- (no foreign key: deleting a business deletes its journals first).
CREATE TABLE accounting_opening_drafts (
    workspace_id BIGINT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
    opening_date DATE NOT NULL,
    balances JSONB NOT NULL,
    version INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),
    status TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'posted', 'cancelled')),
    journal_id BIGINT,
    updated_by BIGINT,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK ((status = 'posted') = (journal_id IS NOT NULL))
);
