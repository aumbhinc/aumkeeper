-- Service businesses take quote requests online (#1192 WP06). A product
-- marked online_inquiry shows "Request a quote" in the store, and the
-- request is kept here for the owner. No pickup address, stock or cart
-- is involved.
ALTER TABLE products ADD COLUMN IF NOT EXISTS online_inquiry BOOLEAN NOT NULL DEFAULT FALSE;

CREATE TABLE IF NOT EXISTS service_inquiries (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    -- The item asked about; the name is kept in case the item is deleted.
    product_id BIGINT REFERENCES products(id) ON DELETE SET NULL,
    product_name TEXT NOT NULL DEFAULT '' CHECK (length(product_name) <= 200),
    name TEXT NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 120),
    email TEXT NOT NULL DEFAULT '' CHECK (length(email) <= 254),
    phone TEXT NOT NULL DEFAULT '' CHECK (length(phone) <= 40),
    message TEXT NOT NULL CHECK (length(btrim(message)) BETWEEN 1 AND 2000),
    -- One per form: a double tap or a resend stores the request once.
    token TEXT NOT NULL CHECK (length(token) BETWEEN 16 AND 100),
    status TEXT NOT NULL DEFAULT 'new' CHECK (status IN ('new', 'answered', 'closed')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT service_inquiries_contact CHECK (email <> '' OR phone <> ''),
    CONSTRAINT service_inquiries_once UNIQUE (workspace_id, token)
);

CREATE INDEX IF NOT EXISTS service_inquiries_inbox ON service_inquiries (workspace_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS service_inquiries_recent ON service_inquiries (created_at);
