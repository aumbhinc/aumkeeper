-- The currency lock as 202612230330 wrote it, before the table goes.
CREATE OR REPLACE FUNCTION workspace_has_amounts(ws BIGINT) RETURNS boolean
LANGUAGE sql VOLATILE AS $$
    SELECT EXISTS (SELECT 1 FROM products WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM price_tiers WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM prospect_menu_items WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM orders WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM parked_sales WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM invoices WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM invoice_payments WHERE workspace_id = ws)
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

-- Back to the 000046 view, then the table it no longer reads.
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
WHERE i.status <> 'void';
DROP TABLE IF EXISTS invoice_payment_returns;
