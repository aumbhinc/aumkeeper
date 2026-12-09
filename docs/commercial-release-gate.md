# AumKeeper 100 — commercial release gate

Refs #145, #46, #47, #45, #67. Record commit SHA, CI run, release ID, tester, date and evidence for every gate. A skipped check is not a pass.

## Automated gate

- Formatting, vet, PostgreSQL migrations, race-enabled tests and build must pass.
- Production deploy must fail if credentials are absent. Verify public /healthz, /readyz and homepage after deployment.
- Health probes establish reachability only, not the deployed commit or business correctness. Verify release identity separately.

## Two-tenant rehearsal

Use disposable staging tenants and test payment credentials. Register and sign in on desktop and phone; create products and customers; sell, fulfill, invoice, download PDF and record payment. Verify inventory, historical costs, tax, receivables and journal reconciliation against known amounts. Add staff, clock in/out, assign and approve tasks. Verify unauthorized cross-tenant reads and writes fail. Test subscription activation, renewal, failure and cancellation. Record results, including any skipped scenarios. Do not run destructive integration tests on production.

For the local engineering check, run the PostgreSQL-backed suite with `TEST_DATABASE_URL` pointed at a disposable database. `TestNewOwnerFirstCashSale` uses two independent owner sessions through the application router and verifies onboarding, a cash sale, staff invitation, stock, invoice PDF access, partial and final collection, and reconciled reports. `TestStripeBillingFlow` and `TestStripeCheckoutAndEventRetries` exercise billing with simulated Stripe responses. The staging rehearsal still needs real email delivery, a Stripe sandbox run and desktop and mobile walkthroughs.

## Operations

Confirm daily backups; restore into an isolated scratch database and record elapsed time and integrity checks. Verify monitoring alert delivery. Record current and prior Fly release IDs and review migration compatibility before rollback; never blindly reverse a destructive migration. Rehearse rollback in staging. Obtain owner approval before live payment or destructive actions.

## Signoff

All P0 launch criteria must have evidence or an explicit owner-approved scope restriction that disables the unfinished capability. Production health checks do not substitute for this signoff. No evidence of completed rehearsal or restore is claimed by this document.
