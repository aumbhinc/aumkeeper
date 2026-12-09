# Commerce release scope (#151)

One inventory. One business. Every sales channel.

## Current main inspection

- GET/POST /online-store: merchant settings, manager access required.
- GET /shop/{slug}: public catalog; GET/POST cart routes registered.
- GET /shop/{slug}/cart/checkout: pickup preview with disabled contact fields and submit button. No POST checkout route registered.
- /online-store/products publishing route absent from main; restore and test before enabling merchant publishing (#109).
- Merchant settings explicitly disclose that order submission, online payments and custom domains are unavailable.

## Release decision proposed

Launch core SaaS separately from commerce if core commercial gates pass. Treat commerce as catalog/cart/checkout preview only. Do not advertise online order acceptance or payment processing until verified. Owner approval required.

## Commerce acceptance gates (reuse #107 and child issues)

1. Manager product publishing: tenant-scoped price, visibility and fulfillment settings; cross-tenant denial tests.
2. Signed pickup checkout: validate quote, expiry, price, tax, stock and tenant in shared transaction; idempotent replay; no duplicate stock deductions or customers.
3. Merchant fulfillment: visible channel and pickup status; cancellation releases stock exactly once; customer confirmation after commit.
4. Financial reconciliation: distinguish unpaid order, payment and revenue; historical cost and tax; no duplicate ledger entries.
5. Custom domain: verified ownership, unique hostname mapping, TLS and tenant routing; reject unverified hosts. No Cloudflare configuration until owner grants access.
6. Release evidence: two isolated tenants, concurrent last-unit checkout, tampered/expired quote, retry, cancellation, end-to-end pickup and financial reconciliation; CI and production smoke test.

Delivery, shipping and online card payments remain separate gates. Picayune G Mart may pilot the workflow but must never be hard-coded. Close #151 only after owner scope approval and verified acceptance evidence. No live order submission enabled by this document.
