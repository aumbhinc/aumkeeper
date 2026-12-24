# Busy workspace performance gate (#67)

Use a disposable PostgreSQL database, never production. Seed one workspace with 50 staff, 10,000 tasks and 5,000 orders, plus representative products, customers, order lines and invoices. Seed a second workspace to verify isolation.

Measure authenticated server response time for dashboard, products, customers, orders, invoices, staff, tasks, timeclock, timesheet, payroll, ledger, reports, team, billing and catalog. Record cold and warm requests, sample size, p50, p95, maximum, HTTP status, response bytes and database configuration. The issue requires every measured page under 500 ms; report failures rather than silently changing the threshold.

Compare EXPLAIN (ANALYZE, BUFFERS) before and after migration 000035 for catalog ordering by lower(name), id and recent orders ordered by created_at DESC, id DESC, scoped by workspace_id. Existing date, order number and payment indexes are retained. Index builds consume storage and can block writes; schedule deployment appropriately. No performance results have been measured yet.

If large lists remain slow, measure response size and query count before introducing server-side pagination or caching. Preserve authorization and tenant filters.

## Large product files (#1415)

One product file holds up to 100,000 products and 20 MB. `TestLargeImport`, `TestLargestImportFiles` and `TestTwoLargeImports` in `cmd/myapp/large_import_test.go` measure it end to end through the real app; `IMPORT_ROWS` changes the size. They need `PERF=1` and a disposable database, and don't run in CI. For figures like a production machine's, build the test with `go test -c` and run it on one CPU (`taskset -c 1`) in a control group with 1 GB of memory.

Measured on 23 Dec 2026 with 100,000 products, one CPU, 1 GB, and Postgres on the same machine. A shared Fly CPU and a database further away are slower.

| Step | Before (limit raised, nothing else) | Now |
| --- | --- | --- |
| Check page, new products | 1.8 s, 344 MB | 1.4 s, 233 MB |
| Check page, price update | 2.7 s, 606 MB | 1.6 s, 284 MB |
| Add | 112 s, 403 MB | 22 s, 304 MB |
| Update every price | 60 s, 561 MB | 8 s, 291 MB |
| Undo the update, then the import | 68 s, 76 s | 8 s, 7 s |
| Another business's 200 products meanwhile | 109 s | 9 s |
| Two such files from two businesses at once | not measured | 48 s, 653 MB |
| Stock count form | 0.9 s, 36 MB sent | 0.08 s, 66 KB sent |
| Choose products for the online store | 7.3 s | 0.25 s |

A machine reads one large file at a time and an ordinary one beside it. While others wait, an import gives up its turn after 10 seconds. A change to the import, or to a page that lists products, should be measured again at this size.
