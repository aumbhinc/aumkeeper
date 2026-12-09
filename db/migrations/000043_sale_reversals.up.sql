CREATE TABLE IF NOT EXISTS sale_reversals (
    id BIGSERIAL PRIMARY KEY,
    order_id BIGINT NOT NULL REFERENCES orders(id) ON DELETE CASCADE,
    token TEXT NOT NULL CHECK (char_length(token) BETWEEN 1 AND 64),
    confirmation TEXT NOT NULL CHECK (char_length(confirmation) = 64),
    kind TEXT NOT NULL CHECK (kind IN ('refund', 'void')),
    reversal_date DATE NOT NULL,
    reason TEXT NOT NULL CHECK (char_length(trim(reason)) BETWEEN 1 AND 500),
    actor_id BIGINT REFERENCES users(id) ON DELETE SET NULL,
    actor_email TEXT NOT NULL,
    net_cents BIGINT NOT NULL CHECK (net_cents >= 0),
    tax_cents BIGINT NOT NULL CHECK (tax_cents >= 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (order_id, token)
);
CREATE TABLE IF NOT EXISTS sale_reversal_items (
    reversal_id BIGINT NOT NULL REFERENCES sale_reversals(id) ON DELETE CASCADE,
    item_id BIGINT NOT NULL REFERENCES order_items(id) ON DELETE CASCADE,
    quantity INTEGER NOT NULL CHECK (quantity > 0),
    restocked BOOLEAN NOT NULL,
    cost_cents BIGINT CHECK (cost_cents >= 0),
    PRIMARY KEY (reversal_id, item_id)
);
CREATE INDEX IF NOT EXISTS sale_reversal_items_item_idx ON sale_reversal_items(item_id);
CREATE TABLE IF NOT EXISTS sale_reversal_tenders (
    reversal_id BIGINT NOT NULL REFERENCES sale_reversals(id) ON DELETE CASCADE,
    payment_id BIGINT NOT NULL REFERENCES invoice_payments(id) ON DELETE CASCADE,
    method TEXT NOT NULL,
    amount_cents BIGINT NOT NULL CHECK (amount_cents > 0),
    PRIMARY KEY (reversal_id, payment_id)
);
CREATE INDEX IF NOT EXISTS sale_reversal_tenders_payment_idx ON sale_reversal_tenders(payment_id);
