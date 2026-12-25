-- Busy workspace for the performance gate (#67): 50 staff, 500 products,
-- 1,000 customers, 5,000 orders (15,000 lines), 2,500 invoices with 1,000
-- payments, 10,000 tasks, 2,000 ratings, 60 days of clock-ins and 120 kept
-- register reports of 500 products each.
INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, wage, status)
SELECT $1, 'Staff' || g, 'Member' || g, (ARRAY['Cashier','Stocker','Manager','Driver'])[1 + g % 4],
       'staff' || g || '@load.test', 15 + g % 10, 'active'
FROM generate_series(1, 50) g;

INSERT INTO products (workspace_id, sku, name, category, price, cost, stock_quantity, reorder_level, status)
SELECT $1, 'SKU-' || lpad(g::text, 5, '0'), 'Product ' || g, (ARRAY['Grocery','Drinks','Snacks','Household','Frozen'])[1 + g % 5],
       (2 + g % 40)::numeric + 0.99, (1 + g % 30)::numeric, (g * 7) % 120, 10, 'active'
FROM generate_series(1, 500) g;

INSERT INTO customers (workspace_id, first_name, last_name, company, email, phone_number, city, state)
SELECT $1, 'First' || g, 'Last' || g, CASE WHEN g % 3 = 0 THEN 'Company ' || g ELSE '' END,
       'customer' || g || '@load.test', '555-' || lpad((g % 10000)::text, 4, '0'), 'Springfield', 'IL'
FROM generate_series(1, 1000) g;

INSERT INTO orders (workspace_id, number, customer_id, order_date, status, subtotal, total, created_at)
SELECT $1, g, c.id, CURRENT_DATE - (g % 180),
       CASE WHEN g % 10 = 0 THEN 'cancelled' WHEN g % 3 = 0 THEN 'open' ELSE 'fulfilled' END,
       0, 0, NOW() - ((g % 180) || ' days')::interval
FROM generate_series(1, 5000) g
JOIN LATERAL (SELECT id FROM customers WHERE workspace_id = $1 ORDER BY id OFFSET (g % 1000) LIMIT 1) c ON true;

INSERT INTO order_items (order_id, product_id, sku, name, quantity, unit_price, line_total)
SELECT o.id, p.id, p.sku, p.name, 1 + (o.number + k) % 4, p.price, p.price * (1 + (o.number + k) % 4)
FROM orders o
CROSS JOIN generate_series(0, 2) k
JOIN LATERAL (SELECT id, sku, name, price FROM products WHERE workspace_id = $1 ORDER BY id OFFSET ((o.number * 3 + k) % 500) LIMIT 1) p ON true
WHERE o.workspace_id = $1;

UPDATE orders o SET subtotal = s.total, total = s.total
FROM (SELECT order_id, SUM(line_total) AS total FROM order_items GROUP BY order_id) s
WHERE s.order_id = o.id AND o.workspace_id = $1;

INSERT INTO invoices (workspace_id, number, order_id, issue_date, due_date, amount, amount_paid, status, paid_on)
SELECT $1, o.number, o.id, o.order_date, o.order_date + 30, o.total,
       CASE WHEN o.number % 4 = 0 THEN o.total ELSE 0 END,
       CASE WHEN o.number % 4 = 0 THEN 'paid' ELSE 'unpaid' END,
       CASE WHEN o.number % 4 = 0 THEN o.order_date + 10 END
FROM orders o WHERE o.workspace_id = $1 AND o.status <> 'cancelled' AND o.number % 2 = 0;

INSERT INTO invoice_payments (workspace_id, invoice_id, paid_on, amount, method)
SELECT $1, i.id, i.paid_on, i.amount, (ARRAY['cash','card','check'])[1 + i.number % 3]
FROM invoices i WHERE i.workspace_id = $1 AND i.status = 'paid' AND i.amount > 0;

INSERT INTO tasks (workspace_id, staff_id, title, priority, status, due_date, created_at, completed_at)
SELECT $1, s.id, 'Task ' || g, (ARRAY['low','medium','high','critical'])[1 + g % 4],
       CASE WHEN g % 4 = 0 THEN 'todo' WHEN g % 7 = 0 THEN 'in_progress' ELSE 'done' END,
       CURRENT_DATE - (g % 120) + 3, NOW() - ((g % 120) || ' days')::interval,
       CASE WHEN g % 4 <> 0 AND g % 7 <> 0 THEN NOW() - ((g % 120) || ' days')::interval + interval '4 hours' END
FROM generate_series(1, 10000) g
JOIN LATERAL (SELECT id FROM staff WHERE workspace_id = $1 ORDER BY id OFFSET (g % 50) LIMIT 1) s ON true;

INSERT INTO task_reviews (workspace_id, task_id, staff_id, staff_name, task_title, completion, quality, timeliness, consistency, overall, reviewed_at)
SELECT $1, t.id, t.staff_id, 'Staff', t.title, 1 + t.id % 5, 1 + (t.id + 1) % 5, 1 + (t.id + 2) % 5, 1 + (t.id + 3) % 5, 3.5, t.completed_at
FROM tasks t WHERE t.workspace_id = $1 AND t.status = 'done' ORDER BY t.id LIMIT 2000;

INSERT INTO time_entries (staff_id, clock_in, clock_out)
SELECT s.id, d + time '09:00', d + time '17:00'
FROM staff s CROSS JOIN generate_series(CURRENT_DATE - 60, CURRENT_DATE - 1, interval '1 day') d
WHERE s.workspace_id = $1 AND extract(isodow FROM d) < 6;

INSERT INTO pos_imports (workspace_id, register, kind, file_name, first_day, last_day, through_day, by_day, sales_hash, fingerprint, row_count, skipped_count, net_cents, tax_cents, includes_tax, unsure, before_discounts, tax_unclear, cautions, created_email)
SELECT $1, 'Main register', 'items', 'day-' || g || '.csv', CURRENT_DATE - g, CURRENT_DATE - g, CURRENT_DATE - g, true, lpad(to_hex(g), 64, '0'), lpad(to_hex(g), 64, '0'), 500, 0, 249500, 0, false, true, true, false,
       ARRAY['The file has no discounts column, so sales are "Gross", before any discounts.'], 'busy@example.com'
FROM generate_series(0, 119) g;

INSERT INTO pos_import_facts (import_id, position, workspace_id, day, code, name, category, row_count, quantity_milli, net_cents, tax_cents, cost_cents)
SELECT i.id, g, $1, i.first_day, 'SKU-' || lpad(g::text, 5, '0'), 'Product ' || g, 'Grocery', 1, 1000 * (1 + g % 4), 499, 0, CASE WHEN g % 3 = 0 THEN NULL ELSE 300 END
FROM pos_imports i CROSS JOIN generate_series(1, 500) g WHERE i.workspace_id = $1;

INSERT INTO pos_import_days (workspace_id, register_key, day, import_id)
SELECT $1, 'main register', first_day, id FROM pos_imports WHERE workspace_id = $1;

ANALYZE;
