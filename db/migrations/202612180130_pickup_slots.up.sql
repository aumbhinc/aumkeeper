-- Scheduled pickup times with a capacity per slot (#531). A store with no
-- row here, or with no pickup hours, keeps taking orders as before.
CREATE TABLE storefront_pickup_slots (
    workspace_id bigint PRIMARY KEY REFERENCES storefronts(workspace_id) ON DELETE CASCADE,
    slot_minutes smallint NOT NULL CHECK (slot_minutes BETWEEN 5 AND 240),
    capacity smallint NOT NULL CHECK (capacity BETWEEN 1 AND 100)
);

-- The slot an online pickup order reserved. The row belongs to its order, so
-- a cancelled order (status 'cancelled') stops counting against capacity.
CREATE TABLE pickup_order_slots (
    order_id bigint PRIMARY KEY REFERENCES orders(id) ON DELETE CASCADE,
    workspace_id bigint NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    slot_start timestamptz NOT NULL,
    slot_end timestamptz NOT NULL CHECK (slot_end > slot_start)
);
CREATE INDEX pickup_order_slots_start ON pickup_order_slots (workspace_id, slot_start);
