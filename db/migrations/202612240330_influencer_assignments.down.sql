-- Drops every assignment and its contribution record. Grants issued for an
-- assignment stay in aum_access_grants until they expire (30 days at most)
-- or are revoked; to stop them now, revoke them before running this:
--   UPDATE aum_access_grants SET revoked_at = NOW()
--   WHERE revoked_at IS NULL AND id IN (SELECT grant_id FROM influencer_assignments);
DROP TABLE IF EXISTS influencer_contributions;
DROP TABLE IF EXISTS influencer_assignments;
DROP FUNCTION IF EXISTS preserve_influencer_contribution();
