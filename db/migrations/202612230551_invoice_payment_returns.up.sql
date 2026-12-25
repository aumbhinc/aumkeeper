-- Money given back when an invoiced order is cancelled (#1371).
--
-- Cancelling a paid pickup removes its payments and voids the invoice.
-- Each removed payment leaves one row here, so the day it came in keeps its
-- receipt and the day it was given back shows the refund. payment_id is the
-- removed row's id, so it has no foreign key.
CREATE TABLE invoice_payment_returns (
    id           BIGSERIAL   PRIMARY KEY,
    workspace_id BIGINT      NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    invoice_id   BIGINT      NOT NULL REFERENCES invoices(id) ON DELETE CASCADE,
    payment_id   BIGINT      NOT NULL,
    method       TEXT        NOT NULL,
    cents        BIGINT      NOT NULL CHECK (cents > 0),
    paid_on      DATE        NOT NULL,
    returned_on  DATE        NOT NULL,
    returned_by  BIGINT      REFERENCES users(id) ON DELETE SET NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, payment_id)
);

-- The first two branches are unchanged from 000046.
CREATE OR REPLACE VIEW financial_tender_events AS
SELECT p.workspace_id, p.paid_on AS business_date, p.id AS payment_id,
       NULL::bigint AS reversal_id, NULL::text AS reversal_kind,
       i.id AS invoice_id, i.number AS invoice_number, o.number AS order_number,
       c.id AS customer_id, p.method, (p.amount * 100)::bigint AS cents
FROM invoice_payments p
JOIN invoices i ON i.id = p.invoice_id AND i.workspace_id = p.workspace_id
JOIN orders o ON o.id = i.order_id AND o.workspace_id = i.workspace_id
JOIN customers c ON c.id = o.customer_id AND c.workspace_id = o.workspace_id
WHERE i.status <> 'void'
UNION ALL
SELECT o.workspace_id, r.reversal_date, p.id, r.id, r.kind, i.id, i.number,
       o.number, c.id, t.method, -t.amount_cents
FROM sale_reversal_tenders t
JOIN sale_reversals r ON r.id = t.reversal_id
JOIN orders o ON o.id = r.order_id
JOIN invoice_payments p ON p.id = t.payment_id AND p.workspace_id = o.workspace_id
JOIN invoices i ON i.id = p.invoice_id AND i.workspace_id = p.workspace_id AND i.order_id = o.id
JOIN customers c ON c.id = o.customer_id AND c.workspace_id = o.workspace_id
WHERE i.status <> 'void'
UNION ALL
-- A returned payment: in on the day it was paid, out on the day it was given back.
SELECT b.workspace_id, e.business_date, b.payment_id, e.reversal_id, e.reversal_kind,
       i.id, i.number, o.number, c.id, b.method, e.cents
FROM invoice_payment_returns b
JOIN invoices i ON i.id = b.invoice_id AND i.workspace_id = b.workspace_id
JOIN orders o ON o.id = i.order_id AND o.workspace_id = i.workspace_id
JOIN customers c ON c.id = o.customer_id AND c.workspace_id = o.workspace_id
CROSS JOIN LATERAL (VALUES
    (b.paid_on, NULL::bigint, NULL::text, b.cents),
    (b.returned_on, b.id, 'refund'::text, -b.cents)
) AS e(business_date, reversal_id, reversal_kind, cents);

-- Returned payments are amounts too: they fix the business's currency (#1333).
CREATE OR REPLACE FUNCTION workspace_has_amounts(ws BIGINT) RETURNS boolean
LANGUAGE sql VOLATILE AS $$
    SELECT EXISTS (SELECT 1 FROM products WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM price_tiers WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM prospect_menu_items WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM orders WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM parked_sales WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM invoices WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM invoice_payments WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM invoice_payment_returns WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM ledger_entries WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM accounting_journals WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM accounting_opening_drafts WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM purchase_orders WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM purchase_order_bills WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM stock_receipts WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM payroll_runs WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM staff WHERE workspace_id = ws AND wage <> 0)
        OR EXISTS (SELECT 1 FROM cash_drawer_days WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM cash_drawer_movements WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM bank_deposits WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM processor_settlements WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM pricing_checks WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM workspace_targets WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM workspace_target_changes WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM delegation_policies WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM delegation_decisions WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM delegation_spend WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM startup_plans WHERE workspace_id = ws)
$$;
