-- Fulfillment recognizes sales. A reversal belongs to its own business date.
CREATE OR REPLACE VIEW financial_sales_events AS
SELECT o.workspace_id, o.id AS order_id, o.customer_id, o.order_date AS business_date,
       1 AS sale_count, ((o.total - o.tax) * 100)::bigint AS net_cents,
       (o.tax * 100)::bigint AS tax_cents
FROM orders o
WHERE o.status = 'fulfilled'
UNION ALL
SELECT o.workspace_id, o.id, o.customer_id, r.reversal_date, 0, -r.net_cents, -r.tax_cents
FROM sale_reversals r
JOIN orders o ON o.id = r.order_id AND o.status = 'fulfilled';

-- Money is recognized on the date it was received or returned. Invoice
-- issue dates and cash drawer floats do not create collections.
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
