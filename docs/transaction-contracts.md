# Cross-module transaction and reconciliation contracts

Design for [#471](https://github.com/aumbhinc/aumkeeper/issues/471), checked against main at `b1db283`. The [Business OS inventory](https://github.com/aumbhinc/aumkeeper/pull/480) is the companion requirements document.

## Current transaction boundaries

| Workflow | Entry point and authoritative records | Commit and retry behavior |
|---|---|---|
| Staff sale | [Orders handler](../api/handlers/orders.go) → [order repository](../internal/repository/order_repo.go). Authenticated workspace context scopes the customer, catalog and order. Orders and their line snapshots hold the commercial terms. | An ordinary order starts open and reserves tracked stock. It can be fulfilled or cancelled from open. Cancellation restores tracked quantities. Point-of-sale checkout commits the fulfilled order, stock movements, invoice and applicable tenders together. Reuse the workspace and client token to look up the existing order after an interrupted response. |
| Guest pickup | [Guest checkout](../api/handlers/guest_checkout.go) → [guest order repository](../internal/repository/guest_order.go). The storefront determines the workspace and the server validates the cart against that workspace's catalog. | Order placement and tracked stock changes share a transaction. Email is attempted in the request after commit. A replay with the same valid quote token receives a conflict and does not place or email a second order. The current replay page does not recover the original receipt. A future recovery link must be scoped to the original storefront and authorized confirmation token. |
| Invoice payment | [Invoices handler](../api/handlers/invoices.go) → [invoice repository](../internal/repository/invoice_repo.go). The invoice and tender rows are workspace scoped. | Invoice locking serializes collection. The tender and invoice balance/status commit together. Partial payments leave a balance and full collection marks the invoice paid. An unpaid invoice with no tenders may be voided. A permitted tender removal recalculates the balance and can reopen a paid invoice. Each payment form carries a one-time key (#583), required since #567: a repeated or concurrent submit returns the first result and records one payment and one journal. See the [duplicate-posting audit](audits/567-duplicate-posting-audit.md) for every path that posts to the books. |
| Refund or void | [Orders handler](../api/handlers/orders.go) → [sale reversal repository](../internal/repository/sale_reversal.go). Owners and admins initiate reversals against a fulfilled sale. Reversal headers and lines reference the original sale and preserve the reason and actor. | Use the reversal token for retries. A quote does not write records. Committed reversals record the financial effects and any requested restocking under one transaction. Reconcile against the original line snapshots and prior reversals so quantities and amounts cannot be reversed twice. |
| Stock receipt | [Product catalog repository](../internal/repository/product_catalog_repo.go) applies a workspace-scoped adjustment to a product. The movement stores the signed base-unit quantity, resulting balance, reason and actor. | The product balance and movement commit together. The low-stock link preselects the receiving reason. Supplier receiving needs its own stable receipt-line identity before it can safely replay a quantity adjustment. |
| Plan to task | The [business plan generator](../api/handlers/business_plan.go) builds a plan from form input. It does not persist a plan-to-task link in this snapshot. Workspace tasks have their own [handler](../api/handlers/tasks.go). The [prioritized next steps](../api/handlers/startup_next_steps.go) are generated from the submitted plan inputs. | Proposed contract. Task creation must use the receiving workspace's permissions and validate the assignee in that workspace. If a persistent plan action is introduced, record its task link in the same transaction and return the task on a repeated request. |

Retain workspace ownership on every lookup and join. Where a child row inherits ownership from its parent, verify the parent belongs to the authenticated workspace before reading or changing the child.

## Authorization and recovery

Authenticated app routes use the signed-in workspace and apply the writable-plan guard to mutations. A manager role is specifically required for sale reversals and changing sales tax. Task approval, cancellation, and deletion have manager checks. For plan-to-task, carry over the task service's workspace and assignee checks. A plan generated outside the authenticated workspace must not convey task-write authority.

For an interrupted staff sale, reuse its original client token. The existing [sale recovery route](../api/handlers/orders.go) uses the workspace and token to locate the committed sale. Recover the receipt before issuing a new token. For a reversal, the existing token returns the persisted reversal and confirmation for that order. For receipts without a stable submission ID, compare the recorded movement to the operator's receipt reference before retrying.

Callbacks that change state must record the event identity in the same transaction as the transition. The current Stripe subscription handler implements this with a unique Stripe event ID. A duplicate skips application, while a failed transition rolls back the event insert so delivery can retry. The proposed retail callback contract also requires a stable payment attempt tied to the order. Reconcile an interrupted confirmation against that attempt and provider reference before requesting another charge.

## Reconciliation sources

- Use [financial sales and tender events](../db/migrations/000046_financial_events.up.sql) and their originating order, invoice, payment and reversal records. Sales and cash collection can occur on different business dates. Use the recorded date for the event being reported.
- Use sale-line price, discount, tax and cost snapshots for historical reporting. Apply reversals on their own dates and respect the original cost and quantities, including pack quantities. Current catalog values serve current operations.
- Reconcile tracked stock from posted movements, including sales, cancellations, receipts and restocked returns. Verify the ending balance against the product quantity before introducing location balances.
- The [accountant export](../internal/repository/accountant_export.go) reads fulfilled order and reversal events for sales and the tender event view for payments. Tie exported sales and tender amounts back to those records by workspace and business date.
- The [executive report repository](../internal/repository/report_repo.go) combines financial events with current operational sources such as products and staff. Keep dated financial totals distinct from current balances and counts.
- Billing checkout and retail collection have separate records. [Stripe subscription checkout](../internal/repository/stripe_checkout.go) reserves a workspace-scoped attempt and [subscription processing](../internal/repository/subscription_repo.go) records Stripe event identities. Future retail provider integrations should persist a provider event identity with the transition it applies, and resolve interrupted confirmations against the existing payment and order.

## Dependency and verification matrix

| Issue | Contract to carry forward | Verification |
|---|---|---|
| #455 Financial statements | Financial events, recorded costs, reversals, and invoice/tender reconciliation | Reuse the known totals in [financial reconciliation](../internal/repository/financial_reconciliation_integration_test.go). Add period close and balance-sheet tie-out cases. |
| #457 Supplier receiving | A receipt line creates a durable stock movement in the same transaction. Preserve historical sale costs when receiving changes current cost. | Test duplicate submissions, partial receipts, rollback and tenant isolation. |
| #458 Stock locations | Each transfer references paired movements with a single transfer identity. A completed transfer preserves workspace-wide stock. | Test interrupted and repeated transfers, concurrent sale/transfer and cross-workspace location rejection. |
| #464 Executive view | Use dated sales and tender events plus explicitly current operational measures. | Reuse [executive reporting tests](../internal/repository/report_repo_test.go) and compare totals to the same underlying records. |
| #469 Lifecycle guidance | Infer progress from committed workspace records. Treat owner overrides and task creation as explicit workspace actions. | Test existing workspaces, owner-only override, repeated actions and tenant isolation. |

Reuse the [commercial release gate](commercial-release-gate.md) for first sale, collection, inventory and billing retry evidence. Extend it with standalone payment replay, interrupted pickup confirmation, and stock receipt replay once those contracts are implemented.

## Existing verification

- [First cash sale](../cmd/myapp/first_sale_test.go) exercises the router, sale, invoice collection and reconciled reports. Include this path in the [#145 release evidence](https://github.com/aumbhinc/aumkeeper/issues/145).
- [Financial reconciliation](../internal/repository/financial_reconciliation_integration_test.go) covers discounts, tax, split tenders, partial returns, historical cost and date-scoped totals. [Invoice collection](../internal/repository/invoice_payments_test.go) and [sale reversals](../internal/repository/sale_reversal_test.go) cover their individual state transitions.
- [Pickup confirmation](../cmd/myapp/pickup_confirmation_test.go) and [Stripe checkout and event retries](../internal/repository/stripe_checkout_test.go) cover post-commit confirmation and callback replay. Extend pickup coverage to an authorized recovery of the original confirmation if #442 adds that path.

## Online pickup transitions (#524)

Owners and admins move an online pickup order from the pickup queue. `PickupWorkflowRepository.Transition` locks the order, checks the tenant and the version the page showed, makes the change and records it in `pickup_events` (append-only), all in one transaction.

| Action | From | To | Side effects |
|---|---|---|---|
| accept | new (submitted, awaiting review) | accepted | estimated ready time shown to the customer |
| decline | new, accepted, preparing, ready | declined (order cancelled) | reason required (shown to the customer); stock back once; pickup task cancelled; pending emails dropped and cancellation email queued; refused while the order has an invoice that isn't void, so no money moves |
| prepare | accepted, ready | preparing | pickup task in progress |
| ready | preparing | ready | the "ready" email is a separate, once-only action |
| collect | ready | collected (order fulfilled) | balance must be settled, or an explicit unpaid handoff with a reason records the balance and invoices an order that has no invoice (#1108); pickup task done; never records a payment |

- **Paid at the counter (#1262):** on a ready order with money owed, the pickup queue offers **Paid $X, hand over** with Cash or Card. The form carries the balance it showed. `collect` with `PickupAction.Payment` does everything in one transaction, locking workspace, order, then invoice: after the stage, version and event-key checks, it issues the invoice only if the order's total equals the shown balance, then requires the invoice balance to equal it, records that balance as one payment (form event ID as the request key, same drawer rule and journals as the invoice page) and hands over. Any refusal (stale balance, version or key, closed drawer) writes nothing; a repeat returns the first result (`TestPickupPaidHandoff`). "Hand over unpaid" stays as the exception.
- **Handed over unpaid (#1108):** when the order has no invoice, the same transaction issues it (workspace, order, then invoice locks), dated the business's day and due on the normal invoice terms, so the sale, its tax, its cost and the receivable post once with the handoff and a later payment on the invoice clears it. Stock does not move again. An order whose invoice was voided before the handoff can't have a second one, so it is still handed over with nothing posted, and the pickup order check lists it (`TestUnpaidHandoffReachesTheBooks`).
- **Terminal:** collected and declined. A collected order can't be declined.
- **No-shows (#530):** an owner or admin can decline at any stage before the handoff, for example "Customer didn't collect", which puts the stock back. Automatic expiry of uncollected orders is not implemented (decision open in #530).
- **Money back on a later day (#1371):** declining with **Reverse payments** removes each payment, voids the invoice and keeps the payment in `invoice_payment_returns`. The drawer, reports and exports then show it coming in on the day it was paid and going out on the day of the decline, matching the journals. A closed day's figures don't change.
- **Cancelling from Orders (#760):** an online pickup can't be cancelled outside this contract (`ErrPickupDeclineRequired`). `/orders/{id}/status` with `status=cancelled` runs the same decline: owners and admins only (members get 403), from any stage before the handoff, with a reason the customer sees on their status page, the page's version and a stable event ID (a replay changes nothing; a form ID already spent on another step gets "already used, reload"). The Orders page shows no Cancel button for online pickups; managers decline from the pickup queue. Counter-sale cancels are unchanged.
- **Replays:** each form carries a stable event ID. A repeated submit returns the earlier result and changes nothing.
- **Conflicts:** a submit against an older version, or racing another action, gets "changed" and the page asks to refresh. Exactly one of the racing actions commits.
- **History:** each row records actor, time, prior and new stage, reason, estimate and unpaid balance.
- **Backfill:** the migration gives every existing online pickup order a workflow row and queues no email.

## Stock for counter and online pickup orders (#527)

- **One check for both channels.** A counter sale and an online pickup order both go through `createOrderWithChannel`. It locks the products in id order, checks every line against stock on hand, and refuses the whole order (`ErrInsufficientStock`, naming the product and the units left) before anything is written. So there are no partly applied orders, and two guests and a cashier racing for the last unit get exactly one winner.
- **When stock becomes unavailable:** the moment the order is placed. For online pickup that's guest submission, so stock is held until the handoff. There is no separate hold. One `sale` stock movement per product records it against the order.
- **No second deduction:** accepting, preparing, marking ready and collecting a pickup never move stock. Online pickups can only be fulfilled through the pickup queue (`ErrPickupHandoffRequired`).
- **Release:** declining or cancelling an open order puts its units back exactly once, as one `cancelled` movement per product, under the order lock. A second cancel is refused (`ErrStatusChange`), and an invoiced order can't be cancelled.
- **Retries:** a repeated checkout submit (same checkout token) returns the order already placed and takes nothing.
- **Reconciliation:** each product's stock equals the sum of its stock movements, and every sale or cancellation movement names its order. `TestStockReconcilesAcrossCounterAndPickup` checks this after the race, the retries and the cancellations.
- **Pickup order check (#527).** `/orders/pickups/review` (owners and admins) lists online pickup orders from the last 90 days whose records disagree: no stock taken, stock not returned or returned twice on a cancelled order, a handoff with no invoice, payment or unpaid-handoff record, an unpaid handoff with no invoice, an invoice still owing after handoff, a cancelled order with money paid, or an order status and pickup stage that don't match. It only reads: it never marks an order paid, moves stock or posts to the books, so a person decides each fix. `TestPickupDiscrepancies` covers each kind, a consistent order, tenant isolation, the limit and that no data changes.
- **Payment** stays separate from stock. A pickup handed over with money owed is recorded as an unpaid handoff (#524) with an unpaid invoice (#1108), never as paid.
- **Not implemented, decision needed:** automatic expiry of pickup orders nobody collects, and products whose stock isn't tracked. Every product is stock-tracked today.

## A purchase recorded in one step (#1733)

`/purchasing/buy` records a delivery that came with its invoice. `RecordPurchase` (`internal/repository/purchase_direct.go`) runs the existing purchase order steps: create, approve, receive in full, bill, and pay if it was paid. It has no stock or journal posting of its own.

- **Checked first:** the lines, products, supplier, pay account, tax treatment, a bill above the goods, and the supplier's invoice number. A slip there makes no order. A new supplier is added just before the order and stays if the order then fails.
- **One delivery per invoice number:** a number this supplier already has on a bill, or on a delivery that was never billed, is refused before anything is received, also when an attempt that was cut off had already made this form's order. The order's note carries the number. While it runs, the purchase claims the business, supplier and number (a session advisory lock), so two forms with one invoice cannot both receive. A purchase without a number is not protected. The order page's bill form takes no claim: a number billed there at the same moment can still leave the goods received and the bill refused.
- **Each step commits on its own**, under a key made from the form's. A refused bill or payment leaves the goods received, as an ordinary order that is not billed or not paid yet. The same form sent again finishes what is missing and repeats nothing. If the form now says something else, or someone billed the order by hand, it is refused; the look for another bill is inside the bill's own transaction (`POBillInput.OnlyBill`). A step that Postgres stopped to break a deadlock is tried once more.
- **A bill that differs from the lines** follows the order page's rule: less leaves the rest as not billed; more needs a reason and is recorded as billed ahead. A delivery charge has no line of its own.
- **By the case (#1743):** a line on this form, and on the new order form, may say how many units are in a case (`caseUnits`, 2 to 100,000). Its count is then cases and its cost the cost of one case, on the order line (`purchase_order_lines.pack_units`), the receipt and the bill, so 2 cases at $25.00 are exactly $50.00. Stock moves by cases × case size, and no pack the shop sells is made. The check screen shows the cost of one unit, to four decimals, and compares it with the product's cost; that figure is never stored. The case size is part of what makes a form sent again the same purchase.
- **A product nobody has counted** then reads exactly what arrived, and no longer "not counted yet". The check screen says so (`TestPurchaseOfAProductNobodyCounted`).
