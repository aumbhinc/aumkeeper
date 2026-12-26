-- Read-only production inventory for #1048 (Operation Clean Slate).
--
-- Purpose: show, for every business (workspace), how much is in it, so the
-- founder can decide which businesses are removed and which records must be
-- kept. It removes nothing and changes nothing.
--
-- Read-only: the whole script runs inside BEGIN TRANSACTION READ ONLY and
-- ends with ROLLBACK, uses only SELECT, stops at the first error and gives
-- up on any statement after 15 seconds. The test db/clean_slate_inventory_test.go
-- checks this on every CI run.
--
-- Counts only. No emails, phone numbers, addresses, people's names or free
-- text are read. The business id and name are the only identifying columns.
--
-- Output, query 1: one row per business. Query 2: one summary row.
-- Use: save both result sets as evidence on issue #1048 (the "production
-- inventory per business, counts only" condition in docs/clean-slate.md).
-- Run it again after each removal and compare: every business that was not
-- removed must show the same counts.
-- Plan payments: money received or refunded for a plan paid in person is in
-- plan_payments, also for an order that is not activated yet; the order is in
-- plan_orders. A card plan has a Stripe subscription id on its subscriptions
-- row. All are reported below.
\set ON_ERROR_STOP on

BEGIN TRANSACTION READ ONLY;
SET LOCAL statement_timeout = '15s';

SELECT w.id AS workspace_id,
       w.name AS business_name,
       w.created_at::date AS created_on,
       w.unclaimed,
       (SELECT count(*) FROM workspace_members m WHERE m.workspace_id = w.id) AS members,
       (SELECT count(*) FROM staff s WHERE s.workspace_id = w.id) AS store_staff,
       (SELECT count(*) FROM products p WHERE p.workspace_id = w.id) AS products,
       (SELECT count(*) FROM customers c WHERE c.workspace_id = w.id) AS customers,
       (SELECT count(*) FROM service_inquiries si WHERE si.workspace_id = w.id) AS service_inquiries,
       (SELECT count(*) FROM orders o WHERE o.workspace_id = w.id) AS orders,
       (SELECT count(*) FROM orders o WHERE o.workspace_id = w.id AND o.channel = 'online_pickup') AS online_orders,
       (SELECT count(*) FROM invoices i WHERE i.workspace_id = w.id) AS invoices,
       (SELECT count(*) FROM invoice_payments ip WHERE ip.workspace_id = w.id) AS invoice_payments,
       (SELECT COALESCE(sum(ip.amount), 0) FROM invoice_payments ip WHERE ip.workspace_id = w.id) AS invoice_payments_total,
       (SELECT count(*) FROM plan_orders po WHERE po.workspace_id = w.id) AS plan_orders,
       (SELECT count(*) FROM plan_orders po WHERE po.workspace_id = w.id AND po.status = 'activated') AS plan_orders_activated,
       (SELECT count(*) FROM plan_payments pp WHERE pp.workspace_id = w.id) AS plan_payments,
       sub.status AS subscription_status,
       sub.plan AS subscription_plan,
       sub.payment_method AS subscription_payment_method,
       (COALESCE(sub.stripe_subscription_id, '') <> '') AS has_card_subscription,
       (SELECT count(*) FROM accounting_journals j WHERE j.workspace_id = w.id) AS journal_entries,
       (SELECT count(*) FROM accounting_journals j WHERE j.workspace_id = w.id AND j.posted) AS journal_entries_posted,
       (SELECT count(*) FROM payroll_runs pr WHERE pr.workspace_id = w.id) AS payroll_runs,
       (SELECT count(*) FROM payroll_runs pr WHERE pr.workspace_id = w.id AND pr.status = 'paid') AS payroll_runs_paid,
       (SELECT count(*) FROM time_entries te JOIN staff s ON s.id = te.staff_id WHERE s.workspace_id = w.id) AS time_entries,
       (sf.workspace_id IS NOT NULL) AS storefront_exists,
       COALESCE(sf.enabled, false) AS storefront_published,
       (SELECT count(*) FROM aum_executions ae WHERE ae.workspace_id = w.id) AS aum_executions,
       (SELECT count(*) FROM aum_objectives ao WHERE ao.workspace_id = w.id) AS aum_objectives
FROM workspaces w
LEFT JOIN subscriptions sub ON sub.workspace_id = w.id
LEFT JOIN storefronts sf ON sf.workspace_id = w.id
ORDER BY w.id;

SELECT count(*) AS total_businesses,
       count(*) FILTER (WHERE EXISTS (SELECT 1 FROM invoice_payments ip WHERE ip.workspace_id = w.id)) AS with_invoice_payment,
       count(*) FILTER (WHERE EXISTS (SELECT 1 FROM plan_orders po WHERE po.workspace_id = w.id AND po.status = 'activated')
                           OR EXISTS (SELECT 1 FROM plan_payments pp WHERE pp.workspace_id = w.id)
                           OR EXISTS (SELECT 1 FROM subscriptions s WHERE s.workspace_id = w.id AND COALESCE(s.stripe_subscription_id, '') <> '')) AS with_plan_payment,
       count(*) FILTER (WHERE EXISTS (SELECT 1 FROM invoice_payments ip WHERE ip.workspace_id = w.id)
                           OR EXISTS (SELECT 1 FROM plan_orders po WHERE po.workspace_id = w.id AND po.status = 'activated')
                           OR EXISTS (SELECT 1 FROM plan_payments pp WHERE pp.workspace_id = w.id)
                           OR EXISTS (SELECT 1 FROM subscriptions s WHERE s.workspace_id = w.id AND COALESCE(s.stripe_subscription_id, '') <> '')) AS with_any_payment
FROM workspaces w;

ROLLBACK;
