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
