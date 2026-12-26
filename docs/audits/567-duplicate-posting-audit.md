# Audit #567: duplicate posting across ledger paths

Checked against main at `ae47c4a`. Question: can any request post a business event to the books twice when it is (a) submitted twice, by a double tap or a retried HTTP request, (b) sent twice at the same moment, or (c) retried after the first attempt failed part way through its transaction?

## How the books stop a second journal

Every journal goes through one function, `accounting.PostEntry` ([post.go](../../internal/accounting/post.go)); nothing else inserts into `accounting_journals` or `accounting_lines`.

- **One journal per event.** `accounting_journals` has `UNIQUE (workspace_id, source_key)` ([000030](../../db/migrations/000030_accounting_foundation.up.sql)). `PostEntry` inserts with `ON CONFLICT DO NOTHING`. A concurrent second insert waits for the first transaction and then replays: the same lines return the first journal (`Replayed`), and different lines return `ErrReplayConflict` with nothing written.
- **Atomic with the business event.** Every caller passes its own transaction, so the journal is a savepoint of the sale, payment, drawer action or bill. A failure anywhere rolls back the business rows and the journal together, and a retry starts again from nothing. The header is inserted unposted and marked posted after its lines, in the same transaction, so a half-written journal never commits.
- **What is left to each path** is a stable event identity: a source key that is the same on a retry. When the key is a new row's id (an order, a payment, a reversal, a drawer movement), that row must itself be created once, by a one-time form key checked under a lock. The table below lists both.

## Posting paths

| Path | Source key | Protection against a second event | Tests |
|---|---|---|---|
| Counter sale (`CreateSale`) | `pos-sale:<order>` | One-time client token, unique per workspace (`idx_orders_client_token`), checked after the workspace row is locked; the handler refuses a charge without one | `TestPOSJournalCashWithChange` (retry), `TestRegisterAudit` (retry), `TestPOSJournalAtomic` (rollback), **`TestDuplicatePostingCounterSaleRace`** (8 at once, retry after a failure) |
| Assistant sale draft (#603) | `pos-sale:<order>` | The draft's `client_token` becomes the order's; owned by #912/#913 | `cmd/myapp/assistant_drafts_test.go` |
| Invoice issue | `invoice-issue:<invoice>`, `invoice-cost:<invoice>` | One invoice per order (`idx_invoices_order`), order row locked | `TestInvoiceIssuePostsReceivable`, **`TestDuplicatePostingInvoiceIssueRace`** |
| Invoice payment (`AddPayment`) | `invoice-payment:<payment>` | Form key, unique per workspace (`idx_invoice_payments_request_key`), checked under the workspace and invoice locks; an exact repeat returns the first result, a different payment under the key is refused. **Now required** (see Defect) | `TestRecordPaymentDoubleSubmit`, `TestRecordPaymentConcurrentDoubleSubmit` (rows), `TestInvoicePaymentRetryPostsOnce`, **`TestDuplicatePostingInvoicePaymentRace`** (journals, retry after a failure), **`TestRecordPaymentRequiresOneTimeKey`** |
| Historical invoice opening | `invoice-ar-opening:<invoice>` | Constant per invoice, under the invoice lock | `TestHistoricalInvoiceGetsOpeningOnce` |
| Payment removal (`DeletePayment`) | `invoice-payment-reversal:<payment>` | The payment row is deleted under the invoice lock; a second removal finds nothing (`ErrNotFound`) | `TestInvoicePaymentReversalMirrors`, **`TestDuplicatePostingPaymentRemovalRace`** |
| Invoice marked paid / voided (`SetStatus`) | `invoice-payment:<payment>` / `invoice-issue-reversal:<invoice>`, `invoice-cost-reversal:<invoice>` | Only an unpaid invoice changes, under the invoice lock (`ErrStatusChange` after) | `TestInvoicePaymentSetStatusPaidPosts`, `TestInvoiceVoidMirrorsIssue`, **`TestDuplicatePostingInvoiceStatusRace`** |
| Refund or void of a sale (`ReverseSale`) | `pos-reversal:<reversal>` (and `pos-sale:<order>` for a sale that predates sale journals) | Reversal token, unique per sale, under the order lock; quantities and amounts checked against earlier reversals | `TestSaleReversalReconcilesFullRefund` (2 at once), **`TestDuplicatePostingSaleReversalRetry`** (retry after a failure, 8 at once) |
| Drawer open | `drawer-float:<day>` | One drawer row per day (primary key); only the request that creates it posts | `TestDrawerRetriedOpenAndCloseTokensPostOnce`, **`TestDuplicatePostingDrawerRace`** |
| Drawer paid-in / pay-out | `drawer-movement:<movement>` | Token, unique per day, under the workspace lock; an exact repeat is a no-op, a different movement under the token is refused | `TestDrawerMovementsAndVarianceReachJournal`, `TestCashDrawerReconcilesAndLocksBusinessDay` (retry), **`TestDuplicatePostingDrawerRace`** |
| Drawer close | `drawer-close:<day>` | The day closes once; the same close token replays, another is refused | `TestDrawerRetriedOpenAndCloseTokensPostOnce`, **`TestDuplicatePostingDrawerRace`** |
| Cash opening adjustment | `drawer-opening-adjustment`, then `drawer-opening-adjustment:<n>` for each further one (#1657) | Constant per workspace and adjustment number; the confirmation carries the number of adjustments the owner saw, under the workspace lock | `TestCashOpeningAdjustmentClearsHistoryOnce`, `TestCashOpeningLateCashAfterAdjustment` (2 at once) |
| Supplier bill on a purchase order | `receipt:po-bill-<po>-<key>` | Form key, unique per workspace on the bill link, and the journal key | `TestPurchaseOrderDuplicateAndConcurrentSubmissions` (6 at once) |
| Receipt, bill settlement, vendor payment, credit and payment reversal (books library) | `receipt:<key>`, `bill-paid:<key>`, `vendor-payment:<ref>`, `vendor-credit:<ref>`, `vendor-payment-reversal:<ref>` | Caller's key or reference; the bill's journal row is locked; allocations are unique per (journal, bill) | `TestSplitReceipt`, `TestUnpaidBillAndSettlement`, `TestPartPaymentAndVendorCredit` (retries), `TestOnePaymentAcrossBills` (8 at once), **`TestDuplicatePostingPayablesRace`** |
| Opening balances (books library) | `opening-balances` | Constant per workspace; approval is bound to the draft version | `TestOpeningBalancesPostOnce` |
| Any journal | any | `PostEntry` | `TestPostReplayAndImmutability` (8 at once), `TestPostAtomicWithBusinessEvent` |

Stock receipts, stock counts, transfers, pickup stage changes and guest pickup orders post no journal of their own, except that handing a pickup over unpaid issues the order's invoice through the invoice issue row above (#1108, `TestUnpaidHandoffReachesTheBooks`). A pickup's money goes through the invoice payment row above; its stock is covered by #527 (`TestStockReconcilesAcrossCounterAndPickup`).

## Defect found and fixed

**An invoice payment sent without its one-time key was recorded with no repeat check.** The repository skips the key check for an empty key, and the service passed an empty key through. The payment form always carries a key, but a request without one (a page cached from before #583, any other client) that was retried on bad Wi-Fi recorded the payment, and its `invoice-payment:<id>` journal, twice. The counter sale already refuses a charge without its key for the same reason. `InvoiceService.RecordPayment` now refuses a missing or malformed key ("This form expired. Reload the page and try again.") before anything is written. `TestRecordPaymentRequiresOneTimeKey` fails on main and passes with the fix. Marking an invoice paid in full stays keyless: only an unpaid invoice can be marked paid, under the invoice lock.

## Not covered here

- Approval preview and binding of assistant drafts: #912, #913.
- Processor settlements (#851) are not on main.
