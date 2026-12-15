# Audit #543: customer history through support resolution

Trace of the current build (main at e7ae4a2). All records are synthetic; the tests run against CI's disposable Postgres (`TEST_DATABASE_URL`). Status: supported, partial or missing.

## Acceptance criteria

| # | Criterion | Status | Evidence |
|---|---|---|---|
| 1a | Two customers sharing a name get purchases, partial payments and returns attached to the right person | Supported | `TestAudit543SameNameCustomersKeepSeparateHistory` (`internal/repository/audit_543_customer_history_test.go`). Orders, invoices and payments key on `customer_id`, not on name. |
| 1b | Customer balance reconciles with order history | Supported | Same test: statement closing (`CustomerStatement`, `internal/repository/customer_statement.go`) = customer card unpaid (`customerRepository.Activity`) = a direct sum over that customer's invoices. Also `TestCustomerStatementReconciles`. |
| 1c | Name matches never merge people silently | Supported | Same test: `FindDuplicateCustomers` only suggests; both records remain. |
| 2a | Open a case from a sale, assign, record evidence, resolve | Missing | No case entity or migration exists. Tracked by #460 (open). |
| 2b | Support notes stay private | Missing | No separate case notes. `customers.notes` is a single free-text field shown to anyone who can open the customer; it is not a private support channel. Tracked by #460 ("internal notes"). |
| 2c | Resolution alone cannot issue a refund | Partial | There is nothing to resolve yet. The refund path is guarded independently: owner/admin only, quote plus confirmation, idempotent token (`ReverseSale`, `internal/repository/sale_reversal.go`). `TestAudit543RefundNeedsAuthorityAndConfirmation` shows a finished task moves no money, a restricted member role is refused, and a missing or forged confirmation writes nothing. The case-to-refund handoff itself is #460 / #447 work. |
| 3a | Reopen a case; ownership, timestamps | Missing | Depends on cases (#460). Tasks can be reopened (`TaskService.ApplyAction`), but they are not cases. |
| 3b | Duplicate reminders | Missing | No customer reminders. Pickup emails exist for orders only (`internal/repository/pickup_notifications.go`). |
| 3c | Contact consent; transactional vs promotional | Missing | No consent field or send gate. New issue #812. |
| 3d | Merges preserve cases and order references | Partial | Orders, invoices, documents and balances move and totals are kept, with an audit row in `customer_merges`: `TestCustomerMerge` (closed #437). Cases cannot be preserved because they do not exist (#460 must reference customers in the merge). |
| 4a | Capture expected vs observed, build revision, sanitized evidence | Partial | This document and the tests are the capture. No in-product evidence capture. Release regression suite is #145. |
| 4b | Repeatable regression check for the critical path | Partial | The two new tests plus `TestCustomerMerge`, `TestCustomerStatementReconciles`, `TestSaleReversalReconcilesFullRefund` run in CI. The support half of the path cannot be covered until #460 lands. |

## Verification list from the issue

- Simulated message sink: not applicable yet (no outbound customer messages besides pickup status).
- Duplicate records: covered (1a, 1c, merge).
- Revoked consent: missing (#812).
- Reassignment: missing (#460).
- Restricted staff role: covered for refunds (2c).
- Second store: covered; another workspace sees no statement, activity or merge suggestions for these customers.

## Defects found

None in existing financial code.

## Gap issues

- #460 support cases (existing): 2a, 2b, 3a, 3b, 3d.
- #812 contact consent (new): 3c.
- #145 release regression suite (existing): 4a, 4b.
