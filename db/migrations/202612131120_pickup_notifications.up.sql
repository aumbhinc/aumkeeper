-- Pickup emails are recorded in the same transaction as the change that
-- causes them, then delivered (and retried) from this table (#529).
-- One row per order, event, recipient and channel, so a repeat or a second
-- worker never sends a second copy.
CREATE TABLE pickup_notifications (
    id bigserial PRIMARY KEY,
    workspace_id bigint NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    order_id bigint NOT NULL REFERENCES orders(id) ON DELETE CASCADE,
    event text NOT NULL CHECK (event IN ('received', 'store_received', 'ready', 'cancelled', 'collected')),
    channel text NOT NULL DEFAULT 'email' CHECK (channel IN ('email')),
    recipient text NOT NULL CHECK (recipient <> ''),
    -- pending: waiting to send; sending: one worker holds it until lease_until;
    -- accepted: the mail provider took it (delivery itself is not confirmed);
    -- failed: will not be retried without a person; suppressed: no longer relevant.
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'sending', 'accepted', 'failed', 'suppressed')),
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at timestamptz NOT NULL DEFAULT NOW(),
    lease_until timestamptz,
    accepted_at timestamptz,
    -- A short reason code (never an address, a link or provider text).
    reason text NOT NULL DEFAULT '',
    resent_by bigint REFERENCES users(id) ON DELETE SET NULL,
    resent_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, order_id, event, recipient, channel)
);
CREATE INDEX idx_pickup_notifications_due ON pickup_notifications(next_attempt_at) WHERE status = 'pending';
CREATE INDEX idx_pickup_notifications_lease ON pickup_notifications(lease_until) WHERE status = 'sending';
CREATE INDEX idx_pickup_notifications_order ON pickup_notifications(order_id);
