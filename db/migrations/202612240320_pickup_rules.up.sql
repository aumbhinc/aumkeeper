-- Each store's own pickup rules (#1556). A store with no row here uses the
-- defaults in domain.DefaultPickupRules.
CREATE TABLE storefront_pickup_rules (
    workspace_id bigint PRIMARY KEY REFERENCES storefronts(workspace_id) ON DELETE CASCADE,
    accept_hours smallint NOT NULL CHECK (accept_hours BETWEEN 1 AND 168),
    hold_booked boolean NOT NULL,
    collect_days smallint NOT NULL DEFAULT 0 CHECK (collect_days BETWEEN 0 AND 60), -- 0: never released
    policy_note text NOT NULL DEFAULT '' CHECK (char_length(policy_note) <= 300)
);

-- The rules an online pickup order was placed under, so changing a rule
-- never changes an order that a customer already placed. An order with no
-- row, placed before this, keeps the 48 hours and is never released.
CREATE TABLE pickup_order_rules (
    order_id bigint PRIMARY KEY REFERENCES orders(id) ON DELETE CASCADE,
    workspace_id bigint NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    accept_hours smallint NOT NULL CHECK (accept_hours BETWEEN 1 AND 168),
    hold_booked boolean NOT NULL,
    collect_days smallint NOT NULL DEFAULT 0 CHECK (collect_days BETWEEN 0 AND 60),
    policy_note text NOT NULL DEFAULT '' CHECK (char_length(policy_note) <= 300)
);
CREATE INDEX pickup_order_rules_workspace ON pickup_order_rules (workspace_id);

-- The reminder a customer must get at least a day before a ready order is
-- released.
ALTER TABLE pickup_notifications DROP CONSTRAINT IF EXISTS pickup_notifications_event_check;
ALTER TABLE pickup_notifications ADD CONSTRAINT pickup_notifications_event_check
    CHECK (event IN ('received', 'store_received', 'ready', 'cancelled', 'collected', 'quote_received', 'collect_reminder'));
