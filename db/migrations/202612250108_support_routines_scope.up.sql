-- Owners can also let AumKeeper staff prepare their routines (#1683): the
-- answers about the store, its times and a set, all as drafts. Only the
-- owner turns routines on. The list keeps 'design' from #1403.
ALTER TABLE support_delegations DROP CONSTRAINT support_delegations_scopes_check;
ALTER TABLE support_delegations ADD CONSTRAINT support_delegations_scopes_check
    CHECK (cardinality(scopes) > 0 AND scopes <@ ARRAY['info','catalog','design','routines']);

-- When AumKeeper staff entered a store's answers or times, and who. They
-- are estimates: nothing can be turned on until the owner has read and
-- confirmed them, which clears both columns.
ALTER TABLE routine_settings ADD COLUMN estimated_at TIMESTAMPTZ;
ALTER TABLE routine_settings ADD COLUMN estimated_by TEXT NOT NULL DEFAULT '' CHECK (char_length(estimated_by) <= 254);
