DELETE FROM aum_access_events WHERE event = 'refused';
ALTER TABLE aum_access_events DROP CONSTRAINT aum_access_events_event_check;
ALTER TABLE aum_access_events ADD CONSTRAINT aum_access_events_event_check
    CHECK (event IN ('granted', 'revoked', 'used'));
