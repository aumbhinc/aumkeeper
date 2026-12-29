# Commerce release scope (#151)

One inventory. One business. Every sales channel.

**Shopify:** AumKeeper does not integrate with Shopify. It has its own online ordering: a store's catalog sells from its AumKeeper storefront, and orders go to the owner to process (founder decision, December 2026). No code in this repository talks to Shopify. Migration `202612112145_shopify_connections` created two tables, `shopify_connections` and `shopify_product_snapshots`, that no Go code reads or writes (checked 18 Dec 2026). The product import (`/products/import`) reads a product export file that an owner downloads from Shopify or Square and uploads (#1104); it is a file upload that reaches no Shopify or Square account and keeps nothing in sync.

## Current main inspection

- GET/POST /online-store: merchant settings, manager access required.
- GET /shop/{slug}: public catalog; GET/POST cart routes registered.
- POST /shop/{slug}/aum: Aum in the store (#1746). It finds published products and changes the cart in the customer's words, by rules in `internal/shopaum`, with no AI model or outside service and nothing typed stored or logged. Every cart change passes the cart's own price, stock and quantity checks. It never places an order: it links to checkout, where the customer confirms.
- GET /shop/{slug}/cart/checkout: the pickup checkout page. `POST /shop/{slug}/cart/checkout` (guest pickup order submit) is registered only when `STOREFRONT_ORDERS_ENABLED=true` and `CHECKOUT_SIGNING_KEY` is at least 32 bytes (`cmd/myapp/main.go:454-455,587`); without them the page is a preview with ordering off.
- GET/POST /online-store/products: merchant product publishing, manager access required.
- Merchant settings say "Checkout is in preview" while ordering is off (`api/handlers/commerce_pages/merchant_store.html:14`). Custom domains are covered in [custom-domains.md](custom-domains.md) and are off unless `CUSTOM_DOMAINS_ENABLED=true` (`cmd/myapp/custom_domains.go:20`).

## Release decision proposed

Launch core SaaS separately from commerce if core commercial gates pass. Treat commerce as catalog/cart/checkout preview only. Do not advertise online order acceptance or payment processing until verified. Owner approval required.

## Commerce acceptance gates (reuse #107 and child issues)

1. Manager product publishing: tenant-scoped price, visibility and fulfillment settings; cross-tenant denial tests.
2. Signed pickup checkout: validate quote, expiry, price, tax, stock and tenant in shared transaction; idempotent replay; no duplicate stock deductions or customers.
3. Merchant fulfillment: visible channel and pickup status; cancellation releases stock exactly once; customer confirmation after commit.
4. Financial reconciliation: distinguish unpaid order, payment and revenue; historical cost and tax; no duplicate ledger entries.
5. Default storefront subdomains: platform-owned wildcard HTTPS, tenant routing and rejection of unverified hosts. Custom hostname onboarding is built separately behind `CUSTOM_DOMAINS_ENABLED`; see [custom-domains.md](custom-domains.md).
6. Release evidence: two isolated tenants, concurrent last-unit checkout, tampered/expired quote, retry, cancellation, end-to-end pickup and financial reconciliation; CI and production smoke test.

Delivery, shipping and online card payments remain separate gates. Picayune G Mart may pilot the workflow but must never be hard-coded. Close #151 only after owner scope approval and verified acceptance evidence. No live order submission enabled by this document.

## Preview regression checks (#117)

`TestStorefrontHostRouting` uses two PostgreSQL-backed shops to verify storefront host routing, cart and checkout isolation, same-origin cart updates, read-only checkout and the shared cart/checkout rate limit. The release gate still requires staging smoke tests and a rollback plan.

With `STOREFRONT_ORDERS_ENABLED`, `TestGuestCheckoutReleaseGates` submits pickup orders through the public routes. It verifies that cross-site submits are refused, that a quote only works at the store that signed it and fails if tampered with, that invalid contact details are refused, and that submits share the cart/checkout rate limit. It also verifies that eight simultaneous submits of one quote place one order, take stock once and create one guest customer, and that six shoppers racing for the last unit produce one order and zero stock, while the others see a sold-out message. `TestGuestPickupIntegration` and `TestCheckoutQuoteSecurity` cover the same rules at the repository and quote level.

## Default storefront domains

- The host in `BASE_URL` serves the existing `/shop/<slug>` links.
- Set `STOREFRONT_BASE_DOMAIN` to a dedicated, AumKeeper-controlled DNS domain such as `shops.aumkeeper.com` after its wildcard DNS and TLS certificate route to the app and the proxy preserves `Host`. Leave it unset until that setup is ready. Then `https://<slug>.<domain>/` serves only the corresponding enabled storefront and its cart and checkout preview.
- Each saved slug is permanently reserved for its workspace. An old slug goes offline when the shop renames, disables or deletes it. The same workspace can restore a previous slug. A deleted workspace's reservations remain unavailable with the workspace reference cleared.
- Before enabling the wildcard in production, verify TLS and routing with two test shops, a missing shop, a disabled shop and a mismatched shop path. Keep the confirmed legacy URLs as a fallback.
- To disable subdomain routing, remove the wildcard from public ingress and unset `STOREFRONT_BASE_DOMAIN`. Keep the slug reservations when rolling back the app to preserve ownership history. The down migration removes that history and should only be used if retiring the reservation system entirely.
