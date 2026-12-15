-- Support cases (#460): a complaint, question, return or warranty claim for
-- a customer, optionally about one sale, with an owner, a due date and a
-- private history. A case only records; it never changes an order, payment,
-- ledger or stock row. Notes live in support_case_events and are for staff
-- only: nothing customer-facing reads these tables.
CREATE TABLE support_cases (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    -- The customer and sale stay as links; if either is deleted the case
    -- keeps its history, with the customer's name saved when it was opened.
    customer_id BIGINT REFERENCES customers(id) ON DELETE SET NULL,
    customer_name TEXT NOT NULL DEFAULT '',
    order_id BIGINT REFERENCES orders(id) ON DELETE SET NULL,
    kind TEXT NOT NULL CHECK (kind IN ('question', 'complaint', 'return', 'warranty')),
    subject TEXT NOT NULL CHECK (char_length(subject) BETWEEN 1 AND 200),
    details TEXT NOT NULL DEFAULT '' CHECK (char_length(details) <= 2000),
    status TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'waiting', 'resolved')),
    assigned_to BIGINT REFERENCES users(id) ON DELETE SET NULL,
    due_date DATE,
    resolution TEXT NOT NULL DEFAULT '' CHECK (char_length(resolution) <= 2000),
    resolved_at TIMESTAMPTZ,
    resolved_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    reopened_count INTEGER NOT NULL DEFAULT 0,
    reopened_at TIMESTAMPTZ,
    opened_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK ((status = 'resolved') = (resolved_at IS NOT NULL))
);
CREATE INDEX support_cases_workspace_status_idx ON support_cases(workspace_id, status, id DESC);
CREATE INDEX support_cases_customer_idx ON support_cases(workspace_id, customer_id);
CREATE INDEX support_cases_order_idx ON support_cases(workspace_id, order_id);
CREATE INDEX support_cases_assignee_idx ON support_cases(workspace_id, assigned_to);

-- The case's history, oldest first. Rows are only ever added. kind is one of
-- opened, note, assigned, due, waiting, resumed, resolved, reopened.
CREATE TABLE support_case_events (
    id BIGSERIAL PRIMARY KEY,
    case_id BIGINT NOT NULL REFERENCES support_cases(id) ON DELETE CASCADE,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('opened', 'note', 'assigned', 'due', 'waiting', 'resumed', 'resolved', 'reopened')),
    body TEXT NOT NULL DEFAULT '' CHECK (char_length(body) <= 2000),
    actor_id BIGINT REFERENCES users(id) ON DELETE SET NULL,
    actor_name TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX support_case_events_case_idx ON support_case_events(workspace_id, case_id, id);
