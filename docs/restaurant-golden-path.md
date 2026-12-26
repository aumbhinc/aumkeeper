# Restaurant golden path

Status: current against `main` `8e1802a` (19 Dec 2026). Read-only audit; nothing was run in production. Supports [customer-first-value.md](customer-first-value.md), which stays the general onboarding playbook. This document adds only what is specific to a restaurant.

The path a restaurant owner follows, from sign-up to a profit report:

1. Owner registration
2. Restaurant setup
3. Menu creation
4. Online storefront
5. First dine-in sale
6. First takeaway order
7. First online pickup order
8. Revenue and profitability report

Each step below says what works today, what the owner does around a gap, and the issue that removes the gap. The full gap list is #1159.

## Pilot scenarios (hypothetical)

Delfina's Kitchen (Mexican kitchen, the in-code test business) and an unnamed Chinese restaurant are **prospective** pilots used to walk the path. Neither owner has consented to anything, and neither store is activated. Prospect names stay in the private Drive, not this public repository (Operation Quiet Prosperity, #1255). Before any real step:

- No store is created or published, and no owner is contacted, without founder authorization ([AGENTS.md](../AGENTS.md); Operation Aum Delivery on #776).
- Delfina's Kitchen reference menu exists for platform admins only (`internal/prospectimport/delfina.go`, `POST /admin/prospects/{id}/import-delfina`); its prices are reference values and are never made active. There is no data for the second restaurant, and none is to be invented as if it were real.
- Nothing is promised as a result. Pricing, billing and early access follow [commercial-activation.md](commercial-activation.md): Stripe off, plans not orderable while early access is on.

## 1. Owner registration (works)

Passwordless email link, then a confirm button (`api/handlers/onboarding.go:229-241`); optional two-factor. Traced end to end in [audits/537-first-sale-trace.md](audits/537-first-sale-trace.md).

Owner step: sign up at the home page with the business email, open the link, press **Confirm**.

## 2. Restaurant setup (partial)

- Choose **Restaurant & food service** on `/onboarding`. Today the choice is saved but changes nothing in the product (`internal/services/onboarding_service.go:61-65`). Gap: #1159 (restaurant next steps).
- `/setup/business`: address, phone and pickup hours. **Check the hours before going live:** a store with hours set refuses pickup orders outside them, and a store with no hours takes them at any time.
- Sales tax: one flat rate per business, applied to every item at the counter and online (`internal/repository/order_repo.go:404-407`).

### Tax rule

Existing tax behaviour is kept as it is. Many places tax prepared food, dine-in and takeaway differently, and the rules change by state and city. AumKeeper does not assume one treatment. Any future setting will be **rules data per business and location, chosen for its jurisdiction**, never a constant in code. Until then the owner enters the rate that applies to their sales and confirms it with their accountant.

## 3. Menu creation (works with workarounds)

Add dishes at `/addproduct`, or import a CSV at `/products/import` (preview, then confirm).

- **Stock:** a dish must have stock to be sold or shown online (`internal/services/order_service.go:139`, `api/handlers/cart.go:72-76`). Workaround: enter a large opening stock. Fix: **#1158** made-to-order items (in progress).
- **Options (size, spice):** no modifiers. Workaround: a variant per option, or a note on the sale. Gap: #1159 (kitchen note).
- **Wording:** the form shows retail fields (SKU, Barcode, Wholesale, Reorder level; `api/templates/addproduct.html:273-363`). Leave them blank. Gap: #1159.
- **Food cost:** enter each dish's cost, or the profit report can't calculate gross profit (step 8).
- Menu photo import is not built (#1103).

## 4. Online storefront (works when orders are enabled)

`/online-store` checklist: name and address, contact, hours, at least one available item, then live (`internal/repository/storefront_readiness.go:105-137`). Publish dishes at `/online-store/products`.

Orders are accepted only when `STOREFRONT_ORDERS_ENABLED` is on and `CHECKOUT_SIGNING_KEY` is set; otherwise the store is a preview ([commerce-release-scope.md](commerce-release-scope.md)). Production setting not verified here.

## 5. First dine-in sale (works)

Sale screen `/addorder`: items, discounts (owner or admin), split payment, change due, printable receipt. Marking the sale **Dine-in** comes with #1155 (in review).

## 6. First takeaway order (pending #1155)

On `main` a takeaway sale looks the same as dine-in. #1155 adds Dine-in / Takeaway to counter orders, shown on the order, receipt and history, with a filter. #1156 shows online pickup orders as takeaway and keeps the choice in a saved sale draft.

## 7. First online pickup order (works; pay at pickup)

Customer: `/shop/{slug}` → cart → checkout → order status page. Nothing is charged online; the customer pays at the counter.

Owner: `/orders/pickups` queue: accept, preparing, ready (email if mail is configured), collected. An order with a balance can't be marked collected until payment is recorded through its invoice, or "Hand over unpaid" is ticked (`api/templates/pickup_queue.html:105-145`). Gap: one-tap "Mark paid at pickup" (#1159).

## 8. Revenue and profitability report (works for owners and managers)

`/executive`: sales, tax, gross profit, collected, outstanding, daily bars, top dishes, CSV export. Gross profit shows only when every sale has a cost (`api/handlers/dashboard.go:252-327`). Gap: list the dishes missing a cost (#1159). Dine-in, takeaway and online split arrives after #1155.

## First-day checklist for the owner

1. Sign up and confirm the email.
2. Choose Restaurant & food service; enter the tax rate for your location.
3. Set address and phone; add pickup hours only if orders should come in just while you're open.
4. Add each dish with its price and food cost (and, until #1158, a large stock).
5. Ring up one real dine-in sale and print the receipt.
6. Ring up one real takeaway sale.
7. If online ordering is enabled: publish the menu, place one real pickup order, record its payment, mark it collected.
8. Open `/executive` and check today's sales and gross profit.

Only real sales count as evidence of first value ([customer-first-value.md](customer-first-value.md)); no test orders in production.
