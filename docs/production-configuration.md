# Production configuration and secrets — launch verification (#38)

**Status:** Operator checklist only. No production environment, credentials, provider settings, Stripe live purchase, email delivery, database restore or production readiness is verified by this document.

**Dependencies:** #234 is authoritative for the customer-facing pricing and purchase behavior; #141 verifies Stripe subscription lifecycle; #145 is the final owner-approved release gate. Coordinate email #40, alerts #45, backups #46, rollback #47 and legacy staff-identifier handling #42/#156.

## Approved SaaS catalog

| Plan | Amount | Stripe recurring interval | Quantity |
|---|---:|---|---|
| Free | USD $0 | none (never ordered, never stored on a subscription) | not applicable |
| Intelligent | USD $69 | month | 1 |
| Specialist | USD $690 per location | week | validated location count |

Nothing can be ordered yet. While early access is on (`EarlyAccess = true`, a code constant in `internal/domain/early_access.go:6`), every new order and card checkout is refused and sent back to the billing page (`api/handlers/billing.go:103`); prices are recorded, not sold. Specialist is also shown as Coming soon, with no price, and its orders and checkouts are refused while `SpecialistComingSoon` is true (`internal/domain/subscription.go:237`).

Price history (kept, not rewritten): before the #690 decision some records gave Specialist as USD $500 per location per week, including earlier versions of this table and `docs/commercial-playbook.md`, a 15 Dec 2026 founder chat note, six open issue bodies (#38, #139, #141, #150, #232, #312) and the unmerged branch `claude/specialist-500-price`. They are superseded. USD $690 per week per location is authoritative (#690, 16 Dec 2026; per location confirmed by Founder Executive Order 019, 17 Dec 2026 CT). A Stripe price other than 69000 cents a week makes Specialist card checkout refuse (`internal/services/billing_service.go:222`).

This is the one plan table; other documents link here instead of restating prices. The code defines the plans in `internal/domain/subscription.go` (`Plans`: 6900 cents a month and 69000 cents a week). Intelligent keeps the stored key `standard`, so existing agreements are not repriced, and `intelligent` is accepted as another name for it (`PlanByKey`). `AGENTS.md` (Pricing and billing) records the official plans (#690). The earlier first-year launch offer is retired: every new order is billed per period (`internal/services/billing_service.go:475`, `LaunchOffer: false`). The offer constants in `subscription.go` and the start-fee display in `api/handlers/billing.go:398` remain only for orders placed before the retirement, which keep their terms.

Use distinct live Stripe **recurring** price IDs in `STRIPE_PRICE_ID` and `STRIPE_SPECIALIST_PRICE_ID`. Compare the configured amounts, currencies, intervals and price-product status directly in Stripe. The environment variables are references, not proof of correct prices. No silent migration of existing subscriptions; reconcile existing contract terms, payment schedules, paid-through dates and entitlements before enabling new purchases. A week is not equivalent to a calendar month. Normalized Specialist monthly recurring revenue is USD 690 × 52/12 (USD 2,990) per location, but customer charges recur weekly.

## Controlled operator runbook

1. Identify the production Fly application, connected database, secret-manager permissions, public HTTPS origin, currently deployed commit, expected migration version and rollback plan. Confirm `APP_ENV=production`, `DATABASE_URL`, `BASE_URL` and the intended app. Do **not** write credential values to tickets or logs.
2. Automated Stripe billing stays off until the founder authorizes it (`AGENTS.md`, Pricing and billing). Until then leave `STRIPE_SECRET_KEY`, `STRIPE_WEBHOOK_SECRET`, `STRIPE_PRICE_ID` and `STRIPE_SPECIALIST_PRICE_ID` unset in production. The route `/stripe/webhook` is always registered (`cmd/myapp/main.go:1142`); with no secret key, checkout is disabled (`main.go:1240`), and card payments are offered only when `STRIPE_SECRET_KEY`, `STRIPE_PRICE_ID`, `STRIPE_WEBHOOK_SECRET` and `BASE_URL` are all set (`api/templates.go:18`). After the founder authorizes it, add `STRIPE_SECRET_KEY`, `STRIPE_WEBHOOK_SECRET`, `STRIPE_PRICE_ID` and `STRIPE_SPECIALIST_PRICE_ID` through the platform's protected secrets interface. Configure `<BASE_URL>/stripe/webhook` for `checkout.session.completed` and `customer.subscription.created`, `.updated` and `.deleted`. Check signing-secret mode, required delivery permissions and webhook retries. Do not activate live charges until #234 and #141 provide green regression and isolated test-mode lifecycle evidence and the founder approves the transition.
3. Configure `SMTP_HOST`, `SMTP_PORT`, `SMTP_USERNAME`, `SMTP_PASSWORD`, `MAIL_FROM`, `SALES_EMAIL`, `ADMIN_EMAILS` and `ALERT_EMAILS`. Run the DNS and inbox checks in [email-deliverability.md](email-deliverability.md) (#40). Send controlled sign-in, invite, sales-order and alert tests and verify correct recipients and access controls. Do not share email magic-link URLs. Leave `MAIL_REDIRECT_TO` unset in production: when set, it sends every email to that one inbox.
4. `SSN_ENCRYPTION_KEY` is retired in the application: no Go, SQL, YAML or TOML file reads it, and staff forms ignore SSN inputs (`cmd/myapp/staff_edit_test.go:20`); only `.env.example` still lists it. Do not set it on a new deployment. Whether production data or retained backups still hold ciphertext that needs it is a production fact not checked here (#42/#156). If any do, securely preserve and back up the existing key **outside Fly** with independent recovery controls. Never rotate, remove or re-encrypt production records without a documented compatibility and rollback plan. The columns `staff.ssn` and `staff.ssn_last4` still exist (`db/migrations/000001_create_staff.up.sql:20`, `000008_add_staff_ssn_last4.up.sql:4`), and no Go code reads them. `staff.ssn_last4` holds the last four digits in plain text by design, so the key does not protect them. Founder decision (#156, 16 Dec 2026 05:03Z): collection and exposure are stopped; no column is dropped and no value deleted until legal, payroll and retention requirements are verified.
5. Complete the Operations gate in [commercial-release-gate.md](commercial-release-gate.md#operations) (backups and isolated restore #46, alert test #45, rollback rehearsal #47). Independently verify `/healthz` and `/readyz` and capture evidence that the intended commit/release is serving traffic. Readiness is not the same as billing correctness.
6. In a controlled staging workspace, verify Intelligent and Specialist purchase, location validation, Stripe webhook authenticity/retries, failed payments, renewal, cancellation, correct entitlements and separation from in-store commerce payments. Verify two-tenant isolation. Follow #141 for lifecycle tests. Production live purchase smoke tests require explicit owner approval and safe spending limits; use a dedicated test customer and reconcile any live charges.
7. Capture reviewer, date, environment, commit SHA, release ID, pass/fail evidence links and owner signoff. Mark #38 complete only after actual configuration and verification evidence exists; checking in this runbook does not complete the gate.

### Stripe sandbox lifecycle evidence (#141)

Use a dedicated Stripe sandbox, an isolated AumKeeper deployment and disposable workspaces. Configure both sandbox prices and the signing secret for the sandbox webhook endpoint. The signed webhook should reach the same app and database as Checkout.

- For each plan, create a subscription from the normal billing page. Confirm the Stripe customer, plan, quantity, invoice total and workspace entitlement. Record a provider trial separately from an active paid subscription.
- Exercise renewal, failed payment, recovery and cancellation with sandbox payment methods and Stripe test clocks where supported. Confirm access through the retry period and, after cancellation, Free access with manual work still saving (#730 replaced the earlier read-only state; see [tenant-isolation-audit.md](tenant-isolation-audit.md)).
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

## Automatic expiry of unaccepted online pickup orders (#527)

Each owner sets the rules under **Online store, Pickup, Order rules** (#1556): hours to accept an order (default 48), whether an order booked for a later time waits until that time has ended (default yes), and days to keep a ready order (default 0, never released, until the owner chooses 1 to 60). A ready order is released only when the mail server has taken a reminder to the customer, sent since the order was last made ready, and at least 24 hours have passed since. If that email is waiting, failed or was dropped, the order stays on the staff list. An order past its deadline is cancelled, its stock returns once, and the customer is emailed. An order with an invoice is never cancelled this way. An order keeps the rules it was placed under (`pickup_order_rules`). Orders from before that table existed keep 48 hours, and are never cancelled for not being collected. A background worker checks every 15 minutes (first run 2 minutes after start), cancels at most 50 orders per run, and logs `pickup expiry: expired=… skipped=… failed=… capped=…`. It only ever touches orders placed after `pickup_expiry_go_live.go_live_at`, which the migration `202612152310` records once when it is applied; the backlog from before is never cancelled or emailed by it. Set `PICKUP_EXPIRY_DISABLED=true` to turn the worker off without a deploy of code (restart the app). While it is off, no page or email states an automatic cancellation, and a reminder still waiting to be sent is dropped. Only one machine runs a pass at a time (advisory lock 727002).

## Optional founder contact (#1184)

Leave this off until the operator has an approved receiving number and Cloudflare Turnstile configuration. No SMS gateway or paid forwarding service is required. A visitor who passes the check can see and save the number. Use a dedicated business line. Turnstile limits automation and does not establish identity or phone ownership.

1. Use separate widget configurations for staging and production. Restrict each widget to the exact HTTPS hostname in `BASE_URL`. Put the **public** widget key in `TURNSTILE_SITE_KEY`. Never put the secret there. Store `TURNSTILE_SECRET_KEY` and `FOUNDER_DIRECT_NUMBER` (international format with a leading plus and digits only) in the deployment secret manager. Keep them out of logs, PRs and screenshots.
2. Set `FOUNDER_DIRECT_ENABLED=true` and `FOUNDER_DIRECT_AVAILABLE=true` only when staffed. Restart all instances after a change. Disable either switch and restart to remove both links and return 404 at `/founder-direct`. Existing email support remains available as configured.
3. On staging, verify the Help and Connect links on a phone and desktop. Check keyboard access and support fallback with JavaScript off. Confirm a missing, rejected or replayed challenge never reveals the number. With a fresh challenge confirm the dial and text choices use the approved staging destination without actually calling or texting. Check the verified response is not cached and loads no third-party scripts. Never use real prospect data.
4. POST attempts are limited to five per minute per client on each instance and 60 per minute overall through the shared limiter, with local fallback. Only the aggregate bucket goes to the database. The verification request sends the token and secret to Cloudflare. No sign-in session is granted.
