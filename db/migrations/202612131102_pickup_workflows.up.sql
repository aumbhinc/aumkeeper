CREATE TABLE pickup_workflows (
    order_id integer PRIMARY KEY REFERENCES orders(id) ON DELETE CASCADE,
    checkout_email text NOT NULL DEFAULT '',
    stage text NOT NULL DEFAULT 'new' CHECK (stage IN ('new', 'preparing', 'ready', 'collected')),
    preparing_at timestamptz,
    ready_at timestamptz,
    collected_at timestamptz,
    notice_attempted_at timestamptz,
    notice_result text CHECK (notice_result IN ('sent', 'unconfirmed'))
);
