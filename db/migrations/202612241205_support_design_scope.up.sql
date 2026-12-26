-- Owners can also let AumKeeper staff prepare a website design draft
-- (#1403). It covers storefront_studio_drafts only: the live theme changes
-- when the owner publishes the draft in Store Studio.
ALTER TABLE support_delegations DROP CONSTRAINT support_delegations_scopes_check;
ALTER TABLE support_delegations ADD CONSTRAINT support_delegations_scopes_check
    CHECK (cardinality(scopes) > 0 AND scopes <@ ARRAY['info','catalog','design']);

-- A design draft's number is never used twice, so a page opened on an old
-- draft can't publish or replace a newer one: the store remembers the last.
ALTER TABLE storefronts ADD COLUMN last_studio_revision integer NOT NULL DEFAULT 0 CHECK (last_studio_revision >= 0);
