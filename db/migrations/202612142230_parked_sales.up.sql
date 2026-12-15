-- Parked counter sales (#443). A cashier parks a cart to serve the next
-- customer and resumes it later. A parked sale is not a business record:
-- it posts no sale, payment or stock movement. payload is the cart as the
-- order page keeps it, with each line's unit price when it was parked so a
-- resume can show what changed. A parked sale is resumed or discarded once;
-- resuming takes it off the list for everyone, so two tills can't both
-- finish it.
CREATE TABLE parked_sales (
    id bigserial PRIMARY KEY,
    workspace_id bigint NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    parked_by bigint REFERENCES users(id) ON DELETE SET NULL,
    label text NOT NULL DEFAULT '',
    items integer NOT NULL CHECK (items > 0),
    payload jsonb NOT NULL,
    status text NOT NULL DEFAULT 'parked' CHECK (status IN ('parked', 'resumed', 'discarded')),
    closed_by bigint REFERENCES users(id) ON DELETE SET NULL,
    closed_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT NOW(),
    expires_at timestamptz NOT NULL
);
CREATE INDEX idx_parked_sales_workspace ON parked_sales(workspace_id, status, created_at);
