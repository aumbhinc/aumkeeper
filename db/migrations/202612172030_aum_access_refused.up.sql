-- A request turned away because its specialist grant was revoked or has
-- expired is written to the grant's audit trail (#914), next to the
-- grant, its revocation and each use.
ALTER TABLE aum_access_events DROP CONSTRAINT aum_access_events_event_check;
ALTER TABLE aum_access_events ADD CONSTRAINT aum_access_events_event_check
    CHECK (event IN ('granted', 'revoked', 'used', 'refused'));
