-- Contact consent for promotional messages (#812).
--
-- One row per customer and channel, written only when a customer agrees to
-- promotional messages (or later withdraws). DEFAULT FOR EXISTING CUSTOMERS:
-- no row means no consent, so every existing customer stays opted out of
-- promotional messages until a person records their agreement. Transactional
-- messages (receipts, pickup status, invoices, case replies) never need a row.
CREATE TABLE IF NOT EXISTS customer_contact_consent (
    customer_id BIGINT NOT NULL REFERENCES customers(id) ON DELETE CASCADE,
    channel TEXT NOT NULL CHECK (channel IN ('email', 'sms')),
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    status TEXT NOT NULL CHECK (status IN ('granted', 'withdrawn')),
    -- Where the agreement was given, e.g. 'counter', 'checkout', 'staff'.
    source TEXT NOT NULL CHECK (source <> ''),
    granted_at TIMESTAMPTZ,
    withdrawn_at TIMESTAMPTZ,
    -- Secret in the unsubscribe link of every promotional message.
    unsubscribe_token TEXT NOT NULL UNIQUE,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (customer_id, channel)
);

CREATE INDEX IF NOT EXISTS idx_customer_contact_consent_workspace
    ON customer_contact_consent(workspace_id);
