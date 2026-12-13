# Production configuration and secrets — launch verification (#38)

**Status:** Operator checklist only. No production environment, credentials, provider settings, Stripe live purchase, email delivery, database restore or production readiness is verified by this document.

**Dependencies:** #234 is authoritative for the customer-facing pricing and purchase behavior; #141 verifies Stripe subscription lifecycle; #145 is the final owner-approved release gate. Coordinate email #40, alerts #45, backups #46, rollback #47 and legacy staff-identifier handling #42/#156.

## Approved SaaS catalog

| Plan | Amount | Stripe recurring interval | Quantity |
|---|---:|---|---|
| Standard | USD $69 | month | 1 |
| Specialist | USD $500 per location | week | validated location count |

Use distinct live Stripe **recurring** price IDs in `STRIPE_PRICE_ID` and `STRIPE_SPECIALIST_PRICE_ID`. Compare the configured amounts, currencies, intervals and price-product status directly in Stripe. The environment variables are references, not proof of correct prices. No silent migration of existing subscriptions; reconcile existing contract terms, payment schedules, paid-through dates and entitlements before enabling new purchases. A week is not equivalent to a calendar month. Normalized Specialist monthly recurring revenue is USD 500 × 52/12 per location, but customer charges recur weekly.

## Controlled operator runbook

1. Identify the production Fly application, connected database, secret-manager permissions, public HTTPS origin, currently deployed commit, expected migration version and rollback plan. Confirm `APP_ENV=production`, `DATABASE_URL`, `BASE_URL` and the intended app. Do **not** write credential values to tickets or logs.
2. Add `STRIPE_SECRET_KEY`, `STRIPE_WEBHOOK_SECRET`, `STRIPE_PRICE_ID` and `STRIPE_SPECIALIST_PRICE_ID` through the platform's protected secrets interface. Configure `<BASE_URL>/stripe/webhook` for `checkout.session.completed` and `customer.subscription.created`, `.updated` and `.deleted`. Check signing-secret mode, required delivery permissions and webhook retries. Do not activate live charges until #234 and #141 provide green regression and isolated test-mode lifecycle evidence and the owner approves the transition.
3. Configure `SMTP_HOST`, `SMTP_PORT`, `SMTP_USERNAME`, `SMTP_PASSWORD`, `MAIL_FROM`, `SALES_EMAIL`, `ADMIN_EMAILS` and `ALERT_EMAILS`. Confirm domain-authorized SPF/DKIM/DMARC under #40. Send controlled sign-in, invite, sales-order and alert tests. Verify correct recipients, access controls and inbox placement. Do not share email magic-link URLs.
4. Staff SSNs (#42, #553). Migration `202612131103_drop_staff_ssn` permanently drops `staff.ssn` and `staff.ssn_last4`. Before deploying it, run `SELECT count(*) FROM staff WHERE ssn IS NOT NULL OR ssn_last4 IS NOT NULL;` against production. If the count is above zero, the owner decides whether any of those records must be kept (for example for payroll tax record retention) and exports them to restricted storage first. Keep `SSN_ENCRYPTION_KEY`, preserved **outside Fly**, for as long as any retained export or backup holds ciphertext that needs it; once none does, unset it.
5. Confirm daily database backups and isolated restore per #46, monitoring and a controlled test alert per #45, and deployment rollback rehearsal per #47. Independently verify `/healthz` and `/readyz` and capture evidence that the intended commit/release is serving traffic. Readiness is not the same as billing correctness.
6. In a controlled staging workspace, verify Standard and Specialist purchase, location validation, Stripe webhook authenticity/retries, failed payments, renewal, cancellation, correct entitlements and separation from in-store commerce payments. Verify two-tenant isolation. Follow #141 for lifecycle tests. Production live purchase smoke tests require explicit owner approval and safe spending limits; use a dedicated test customer and reconcile any live charges.
7. Capture reviewer, date, environment, commit SHA, release ID, pass/fail evidence links and owner signoff. Mark #38 complete only after actual configuration and verification evidence exists; checking in this runbook does not complete the gate.

### Stripe sandbox lifecycle evidence (#141)

Use a dedicated Stripe sandbox, an isolated AumKeeper deployment and disposable workspaces. Configure both sandbox prices and the signing secret for the sandbox webhook endpoint. The signed webhook should reach the same app and database as Checkout.

- For each plan, create a subscription from the normal billing page. Confirm the Stripe customer, plan, quantity, invoice total and workspace entitlement. Record a provider trial separately from an active paid subscription.
- Exercise renewal, failed payment, recovery and cancellation with sandbox payment methods and Stripe test clocks where supported. Confirm access through the retry period and read-only access after cancellation.
- Retry the same checkout while its session is open. Confirm the same session is reused and that Checkout redirects to billing management when Stripe already has an open subscription. Resend a handled webhook and confirm the entitlement stays consistent.
- Repeat with a second workspace and verify that each portal, checkout and subscription belongs to the matching Stripe customer. Confirm that one-time merchant checkout leaves SaaS billing unchanged.
- Record the deployment revision and sanitized evidence for both plans. The live smoke test follows separate owner approval.

## Evidence record (metadata only)

| Gate | Verified by / UTC date | Evidence ref | Result / blocker |
|---|---|---|---|
| Production app, HTTPS origin and readiness | | | |
| Stripe live key, mode and both price intervals | | | |
| Signed webhook delivery and lifecycle | | | |
| SMTP sign-in/invite and SPF/DKIM/DMARC | | | |
| Sales/admin permissions and alert delivery | | | |
| Encryption-key backup or documented non-applicability | | | |
| Database backup and isolated restore | | | |
| Rollback rehearsal and owner approval | | | |

Never include secrets, session links, customer data, raw Stripe events, SSNs or unredacted credentials in this record. An unchecked or unverified gate blocks full public paid launch.
