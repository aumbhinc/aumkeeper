CREATE TABLE growth_conversion_events (
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    event_type TEXT NOT NULL CHECK (event_type IN ('workspace_created', 'first_paid_sale', 'in_person_plan_activated')),
    occurred_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (workspace_id, event_type)
);

CREATE INDEX growth_conversion_events_occurred_at_idx ON growth_conversion_events (occurred_at);
