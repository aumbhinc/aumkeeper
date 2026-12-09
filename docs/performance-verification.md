# Busy workspace performance gate (#67)

Use a disposable PostgreSQL database, never production. Seed one workspace with 50 staff, 10,000 tasks and 5,000 orders, plus representative products, customers, order lines and invoices. Seed a second workspace to verify isolation.

Measure authenticated server response time for dashboard, products, customers, orders, invoices, staff, tasks, timeclock, timesheet, payroll, ledger, reports, team, billing and catalog. Record cold and warm requests, sample size, p50, p95, maximum, HTTP status, response bytes and database configuration. The issue requires every measured page under 500 ms; report failures rather than silently changing the threshold.

Compare EXPLAIN (ANALYZE, BUFFERS) before and after migration 000035 for catalog ordering by lower(name), id and recent orders ordered by created_at DESC, id DESC, scoped by workspace_id. Existing date, order number and payment indexes are retained. Index builds consume storage and can block writes; schedule deployment appropriately. No performance results have been measured yet.

If large lists remain slow, measure response size and query count before introducing server-side pagination or caching. Preserve authorization and tenant filters.
