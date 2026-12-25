ALTER TABLE storefronts DROP COLUMN last_studio_revision;
-- Grants that include 'design' lose it; a design-only grant is removed.
DELETE FROM support_delegations WHERE scopes <@ ARRAY['design'];
UPDATE support_delegations SET scopes = array_remove(scopes, 'design') WHERE 'design' = ANY(scopes);
ALTER TABLE support_delegations DROP CONSTRAINT support_delegations_scopes_check;
ALTER TABLE support_delegations ADD CONSTRAINT support_delegations_scopes_check
    CHECK (cardinality(scopes) > 0 AND scopes <@ ARRAY['info','catalog']);
