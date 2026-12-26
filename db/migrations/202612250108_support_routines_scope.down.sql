ALTER TABLE routine_settings DROP COLUMN estimated_by;
ALTER TABLE routine_settings DROP COLUMN estimated_at;
-- Grants that include 'routines' lose it; a routines-only grant is removed.
DELETE FROM support_delegations WHERE scopes <@ ARRAY['routines'];
UPDATE support_delegations SET scopes = array_remove(scopes, 'routines') WHERE 'routines' = ANY(scopes);
ALTER TABLE support_delegations DROP CONSTRAINT support_delegations_scopes_check;
ALTER TABLE support_delegations ADD CONSTRAINT support_delegations_scopes_check
    CHECK (cardinality(scopes) > 0 AND scopes <@ ARRAY['info','catalog','design']);
