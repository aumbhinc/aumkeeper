# Subscription billing, entitlements and offboarding audit

Tracking: #542. Repeatable check: `TestSubscriptionLifecycleAudit` (`cmd/myapp/billing_audit_test.go`), run by CI on every PR against a disposable Postgres with a fake Stripe. No live provider and no real records are involved. Related: entitlements #730, plans #639, export and delete `TestExportAndDeleteBusiness` (`cmd/myapp/data_test.go`), Stripe flow `TestStripeBillingFlow` (`cmd/myapp/billing_test.go`).

Every step checks the stored status, the effective access (manual work always saves) and the server-side entitlement (Free, Intelligent or Specialist), for two businesses that share one login.

| # | Step | Expected | Observed |
|---|---|---|---|
| 1 | Both businesses past their complimentary month and trial | Free; manual work saves | as expected |
| 2 | A subscribes by card | A active and Intelligent; B unchanged | as expected |
| 3 | B's renewal fails | B past due and still Intelligent (grace); A unchanged | as expected |
| 4 | Duplicate events replayed for B | Applied once; nothing changes | as expected |
| 5 | B's payment recovers | B active | as expected |
| 6 | A cancels | A canceled and back on Free; B unchanged | as expected |
| 7 | Late `updated`, out-of-order `created` and an empty `checkout.session.completed` arrive for A's canceled subscription | Stripe's current state wins; A stays canceled | as expected |
| 8 | After cancellation | A's records and both memberships remain: cancelling billing deletes nothing | as expected |
| 9 | A subscribes again (new subscription, same customer) | A active and Intelligent | as expected |
| 10 | A subscription on B's customer whose metadata names A | Ignored: one business's payment never upgrades another | as expected |
| 11 | In-person order for Intelligent (stored plan key `standard`), activated | Active and Intelligent | as expected |
| 12 | 3 days past the paid-through date | Past due (14-day grace), still Intelligent | as expected |
| 13 | 20 days past | Canceled and on Free; manual work still saves | as expected |
| 14 | Late renewal after the lapse | Active; the paid period counts from today, not from the old paid-through date | as expected |
| 15 | Card subscription after a lapsed in-person plan | Accepted; active and Intelligent | as expected |

"Observed" is the result of the check on the PR that added it. CI re-runs it on every change, and a failing step names its number.

## Already covered elsewhere

- **Owner-only export, with no other business's data and no SSNs; deleting needs the exact name and a cancelled paid plan:** `TestExportAndDeleteBusiness`.
- **Forged or unsigned webhooks, a Stripe outage with retries, and merchant checkouts that never provision a plan:** `TestStripeBillingFlow` and `TestStripeDownDrill`.
- **Access after expiry:** Free forever (#730). Pages, saving and export keep working. Only Intelligent features (Aum) stop, on the server.

## Gaps (not code-checkable here)

- **Retention wording.** No page states how long a cancelled business's data is kept, or that cancelling billing does not delete it. The copy belongs with the UX lane, and the policy needs the owner's decision.
- **Scheduled cancellation** (cancel at period end) is managed in Stripe's portal. The app learns the result from webhooks, and the late-event steps above cover that. With Stripe paused, it was not exercised against Stripe's test clocks; do that when card billing resumes.
- **Ordering by the name "intelligent".** An in-person order may name the plan `intelligent` or `standard`: `intelligent` is an alias that stores `standard` (`internal/domain/subscription.go`, `PlanByKey`). Both grant the Intelligent tier (`domain.PlanTier`). Prices are in the [plan table](production-configuration.md#approved-saas-catalog).
- **Merchant subscription charges and customer payments** use separate tables and flows (`subscriptions` and `plan_orders` against `invoice_payments` and storefront orders). This audit touches only the first.
