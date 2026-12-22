# AumKeeper capability register

| | |
|---|---|
| **Purpose** | One list of what AumKeeper can do, with the status each capability has actually reached, so that plans, code, deploys and customer use are never confused. Asked for by Founder Executive Order 016 (#1048). |
| **Owner** | Founder. Maintained by documentation sessions under #1046. |
| **Status** | Draft. Evidence as of 18 Dec 2026, about 05:20Z (`main` at `59b8c84`, the #1071 merge). |
| **Last verified** | 2026-12-18 |
| **Sources** | `cmd/myapp/main.go` route registrations at `59b8c84` (cited below as `main.go:N`); the `internal/`, `api/handlers/` and `db/migrations/` trees; `.github/workflows/`; open milestones and open issues and pull requests read through the GitHub API on 18 Dec; all 339 comments on #776 (the dispatch ledger) read on 18 Dec; GitHub Actions run history for `main`; `AGENTS.md`; `docs/rewards/README.md`. |

> **Update, 18 Dec 2026 about 05:40Z:** release train 9 (#1075) merged after this was written. #1072, #1070, #864, #996 and #1074 are now on `main`; their deploy was not checked here. Rows that cite them as open or under implementation are one step behind.

## How to read this

Each capability has exactly one of seven statuses, taken from evidence only. When the evidence is incomplete the lower status is used and the gap is named.

1. **Planned**: an open issue, milestone or design document exists, and no code for it is on `main`.
2. **Under implementation**: an open pull request or unmerged branch exists, and nothing of it is on `main`.
3. **Implemented**: code is on `main` (package or file and its route or entry point are cited), with tests where they exist. Also used for code on `main` that production cannot reach, because a switch is off or the release that carries it has not finished deploying.
4. **Deployed**: on `main`, a deploy of `main` ran after the merge, and the capability is reachable in production (not behind a switch that is off). Where the production value of the switch it depends on is not recorded anywhere, the row says **deployed (switch state unverified)**.
5. **Production verified**: a recorded check on production of that capability: a #776 smoke result naming it, or a comment showing it seen on production. The deploy smoke check covers only readiness, the home page, the sign-in form and one features page. Its three signed-in checks print UNVERIFIED on every deploy because `SMOKE_SESSION` and `SMOKE_ADMIN_SESSION` are not set, so no signed-in page is production verified by it.
6. **Customer accepted**: a named real customer used and accepted it, and that is recorded. Development, demonstration and test stores are not customers.
7. **Deprecated**: removed or retired.

**Deploy baseline.** Every commit on `main` up to `db0de92` is in production: CI / Deploy run 50221440385 deployed `db0de92` with a passing smoke check (#776, 04:17Z 18 Dec), and Production uptime run 50229592830 passed on it at 05:06Z. The last two commits, `c62855c` and `6011d2f` (custom domain hardening, merged as `59b8c84`), were still deploying when this was written (run 50231021219, in progress at 05:17Z). In the tables, "deployed" without a run number relies on this baseline.

**Production modes that change many rows.**
- **Early access** is on in production: `internal/domain/early_access.go:6` sets `EarlyAccess = true` in code. Every business gets the Intelligent tier free (`internal/domain/entitlement.go:155-156`), no new plan can be ordered or bought (`api/handlers/billing.go:103`), and trial emails do not run (`main.go:217`). Seen on production at 03:36Z 17 Dec (#776): the public pricing says "Free during early access" and shows neither Intelligent nor Specialist.
- **Aum** and the website helper exist only when `ANTHROPIC_API_KEY` is set (`internal/config/assistant.go:35`, `main.go:625`, `api/templates.go:29`). No record shows the key is set in production; #916 still asks for that check. Every Aum row is therefore "switch state unverified".
- **Online pickup orders** need `STOREFRONT_ORDERS_ENABLED=true` and a 32-character checkout key (`main.go:455`); without them `POST /shop/{slug}/cart/checkout` is not registered (`main.go:584-588`).
- **Custom domains** are off in production: `CUSTOM_DOMAINS_ENABLED` (`cmd/myapp/custom_domains.go:21`) is off per the D08 release note (#776, 04:17Z 18 Dec).

## 1. Public site

| Capability | Status | Evidence | Gaps / not verified |
|---|---|---|---|
| Home page with the sign-in form, and the features pages | Production verified | `main.go:483-484`; checks in `internal/smoke/smoke.go:41-45`; "PASS home page, sign-in form, features page" on every train (#776: Train 8, run 50207751535, 03:00Z 18 Dec; D08, run 50221440385, 04:17Z 18 Dec) | Shows only that the pages and the form render. Only `/features/orders` is checked. |
| Industry pages, help, about, free business plan generator, profit margin calculator, pricing checks | Deployed | `main.go:485-524`, `556-560`; signed-in pricing checks `main.go:868-872` (#386) | No recorded production check. #700 and #865 open. |
| In-app feedback and the admin triage list | Deployed | `main.go:1138-1140`; test `cmd/myapp/feedback_triage_test.go` (PR #983; #941 closed on test evidence) | No production check. |

## 2. Sign-up, authentication and access

| Capability | Status | Evidence | Gaps / not verified |
|---|---|---|---|
| Email sign-in link, account creation, business setup and two-factor sign-in (`/auth/start`, `/auth/verify`, `/onboarding`, `/account/two-factor`) | Deployed | `api/handlers/onboarding.go:89-101`; `main.go:671-672`, `1114-1115`, `1187-1188`; `api/handlers/two_factor.go:17`; `internal/totp`; tests `cmd/myapp/auth_lifecycle_test.go`, `golden_path_test.go`, `keyboard_signup_browser_test.go` | Sign-up was never completed on production by a recorded check: sessions had no inbox (#776, 03:36Z 17 Dec). Depends on email delivery (section 15). #936 reopened as not verified on production (#776, 00:04Z 18 Dec); #142 and #537 open. |
| Team invitations, roles and access removal (`/team`, `/invite`) | Deployed | `main.go:1116-1118`; tests `cmd/myapp/access_removal_test.go`, `dashboard_sidebar_roles_test.go`, `background_role_change_test.go` | #541 (invitation through payroll and access removal) open. No production check. |
| In-store register sign-in by device and staff PIN (`/store`, `/store/pin`, `/store/setup`) | Deployed (switch state unverified) | `main.go:726-736`; PINs are off unless `STORE_PIN_KEY` has 32+ characters (`main.go:1320-1330`) | Whether `STORE_PIN_KEY` is set in production is not recorded. |
| Owner-controlled Aum Influencer and support access (grant, revoke; "specialist" in code) | Deployed | `main.go:676-678` (at `3e74394`); PR #886 in Train 2, migration `202612160600` support_delegations, run 50143496592 (#776, 20:14Z 17 Dec) | #870 reopened as not verified on production (#776, 03:00Z 18 Dec); #914 (revocation takes effect at once) open. |

## 3. Workspaces, tenancy and platform administration

| Capability | Status | Evidence | Gaps / not verified |
|---|---|---|---|
| Each business's data kept to that business: signed-in forms bound to their business, cross-business refusal | Deployed | PR #878 (closes #841), deploy run 49723407395 (#776, 05:20Z 16 Dec); `docs/tenant-isolation-audit.md`; tests `cmd/myapp/business_binding_test.go`, `api/handlers/cart_isolation_test.go`, `internal/services/invoice_pdf_isolation_test.go` | The smoke check "signed-in merchant kept out of admin prospects" (`internal/smoke/smoke.go:55`) has never run (no `SMOKE_SESSION`). |
| Business data export, time zone, deletion and audit log (`/data`, `/data/audit`) | Deployed | `main.go:1104-1110`; `api/handlers/data.go:53-59`; tests `cmd/myapp/data_test.go`, `audit_test.go` | No production check. Open finding: deleting a business while an Aum step runs can deadlock and need a retry (#776, 19:41Z 17 Dec); no issue yet. |
| Platform admin: overview, users, growth and conversion counts, prepared stores claimed by their owners (`/admin`, `/admin/prospects`, `/claim/{token}`) | Deployed | `main.go:1149-1186`; owner activation PR #887 in Train 8 (#776, 03:00Z 18 Dec); tests `api/handlers/admin_prospects_test.go`, `owner_claim_test.go` | Admin smoke check UNVERIFIED (no `SMOKE_ADMIN_SESSION`). No claim recorded on production. #939 reopened as not verified on production; #889 and #943 open. |
| Multiple businesses per login, adjustable permissions | Planned | #468 (milestone 6 · Later) | No business-switching route on `main`. |

## 4. Products and inventory

| Capability | Status | Evidence | Gaps / not verified |
|---|---|---|---|
| Products: add, edit, photos, import from a file, catalog PDF and email, per-location stock and transfers | Deployed | `main.go:843-850`, `875-883`; `internal/services/catalog_import.go`; `internal/repository/stock_locations.go:60` (`TransferStock`) | No signed-in production check. #458 (per-location stock, lots) open. |
| Shelf stock counts; suppliers, purchase orders, receiving and supplier bills | Deployed | `main.go:853-855` (#432), `861` (`NewPurchasingHandler(...).Register`, #538); `internal/repository/purchase_orders.go`; tests `stock_count_race_test.go`, `procurement_reconcile_integration_test.go` | #457, #538, #544, #581 open. |
| Moving-average cost kept to 4 decimals; inventory clears to $0.00 at zero stock | Under implementation | PR #1019 (#578), held with #1014 for the #46 restore drill (#776, 03:00Z 18 Dec) | Waits on the founder's restore drill. |

## 5. Point of sale and register

| Capability | Status | Evidence | Gaps / not verified |
|---|---|---|---|
| Counter sale with tax, payment method and today's date; park and resume; returns and reversal (`/addorder`) | Deployed | `main.go:903-913`; PR #803 (#546), deploy and smoke 19:55Z 15 Dec (#776); `internal/repository/sale_reversal.go`; tests `cmd/myapp/first_sale_test.go`, `counter_sale_browser_test.go`, `parked_sales_test.go`, `internal/repository/pos_returns_test.go` | Five-minute first sale not measured on production (#776, 03:36Z 17 Dec); #537 and #584 open. Flaky mobile sale test #1049. |
| Cash drawer, opening cash, card processor settlements and split tenders | Deployed | `main.go:1081`, `1086`; PR #851 in Train 2, migration `202612160450_processor_settlements`, run 50143496592 (#776, 20:14Z 17 Dec); test `cmd/myapp/cash_drawer_test.go` | #546 and #831 open. |

## 6. Sales and customers

| Capability | Status | Evidence | Gaps / not verified |
|---|---|---|---|
| Orders, order search and timeline; customers, duplicate merge, statements, documents and upload requests by private link | Deployed | `main.go:823-842`, `890-899`; tests `cmd/myapp/orders_test.go`, `order_timeline_test.go`, `customers_test.go`, `customer_merge_pages_test.go`, `customer_docs_test.go` | No production check. |
| Invoices with PDF, email and payment recording, posted to the books; opt-in overdue reminders | Deployed | `main.go:193-194`, `1049-1050`; `internal/services/invoice_pdf.go`, `internal/invoicemail`; invoice ledger PR #838 (#776, 23:02Z 15 Dec) | Reminders and invoice email depend on SMTP settings that are not recorded. #583 and #843 open. |
| Customer cases (`/support`) and sales and collections targets on the executive view | Deployed | `main.go:798-808` (#460), `1061-1066`; PR #1039 in Train 5, run 50165639944 (#776, 22:05Z 17 Dec) | #460 and #465 open. |
| Contact consent and one-click unsubscribe | Deployed | `main.go:566-567`; PR #1017 in Train 8, migration `202612171400_contact_consent`, run 50207751535 | #812 open. |
| Leads and quotes | Planned | #459 (milestone 6 · Later) | No code on `main`. |

## 7. Online storefront and pickup orders

| Capability | Status | Evidence | Gaps / not verified |
|---|---|---|---|
| Public storefront: browse, search, cart, checkout summary (`/shop/{slug}`), and the sample store (`/demo/store`) | Production verified | `main.go:522`, `575-583`; seen on a development store on production at 02:59Z 17 Dec: store loads, search, add, cart, checkout with pickup card and totals (#776, Unit 01, 02:59Z 17 Dec); sample store seen after Train 8 (#776, 03:00Z 18 Dec, #995) | Checked on a development store only. |
| Guest pickup order placement (`POST /shop/{slug}/cart/checkout`) | Deployed | `main.go:455`, `584-588`; the contact form and "Place pickup order" button appear only when orders are on (`api/handlers/commerce_pages/guest_checkout.html:48-64`), and both were seen on production at 02:59Z 17 Dec (#776) | Switch state inferred from that page, not recorded as a setting, and not rechecked since. No order has been placed on production; #898 waits for a real customer. |
| Pickup handling: staff queue (accept, ready, collected), unattended-order alert, guest status page and link recovery, pickup hours and slots, no-shows and cancellations | Deployed | `main.go:589-593`, `632`, `901-902`; #526 (closed); PR #1028 (#531) in Train 8, migration `202612180130_pickup_slots`; PR #1027 (#530 part) in Train 7, run 50203705951 | #529, #530, #531 open: nobody has marked a no-show or reversed a paid pickup on production (#776, 02:00Z 18 Dec). |
| Unaccepted orders cancelled after 48 hours with stock returned once; pickup status emails with retry | Deployed (switch state unverified) | `main.go:223-231`; `internal/pickupexpiry`, `internal/pickupmail`; go-live migration `202612152310` (#776, 22:47Z 15 Dec) | `PICKUP_EXPIRY_DISABLED` and SMTP settings not recorded. Never observed on production. |
| Pickup record check (orders whose stock, payment and stage disagree) | Under implementation | Draft PR #864 (#527 criterion 4), Train 9 candidate (#776, 05:07Z 18 Dec) | Not merged. |
| Owner's online store settings, branding, product publishing and launch checklist (`/online-store`) | Deployed | `main.go:668-682`; PR #981 (#980) in Train 1, run 50139873351 | #980 reopened as not verified on production (#776, 00:04Z 18 Dec). #893, #894 open. |
| Shop addresses on `<slug>.aumkeeper.com` | Implemented | Host routing on `main` (`main.go:421`, `STOREFRONT_BASE_DOMAIN`); activation in draft PR #977 | Off in production: `STOREFRONT_BASE_DOMAIN` unset and no wildcard DNS or certificate (#776, 02:02Z 17 Dec). |
| Card payment at online checkout; abandoned cart reminder | Planned | #342, #420 (milestone 6 · Later) | Pickup orders are paid at the counter; nothing is charged online. |

## 8. Store Studio

| Capability | Status | Evidence | Gaps / not verified |
|---|---|---|---|
| Studio draft editing (accents, text size, hero, navigation, categories, SEO, promotion banner), preview, publish, version history and restore | Deployed | `main.go:674-677`, `697-704`; PRs #966, #972, #984 (#932, #934), #991 (#924), #1007/#1003/#1004 (#925-#927) in Train 2, #998 and #1002 (#928, #929) in Train 5, run 50165639944 | #925, #926, #927, #929 reopened as deployed but not verified on production (#776, 00:04Z 18 Dec); #928 and #644 open. The owner walkthrough on production was never done (#776, 05:02Z 17 Dec). |
| Edit the store draft by asking Aum | Planned | #930 (D05a) | A model-output validator exists (`internal/assistant/store_studio_draft.go`) but nothing calls it; no route. |

## 9. Billing and plans

| Capability | Status | Evidence | Gaps / not verified |
|---|---|---|---|
| Plan catalog: Free $0, Intelligent $69/month, Specialist $690/week per location | Implemented | `internal/domain/subscription.go:150-175` (`UnitCents: 6900`, month; `UnitCents: 69000`, week, `PerLocation: true`); `AGENTS.md:39` | Not shown in production while early access is on (#776, 03:36Z 17 Dec). On `main`, `docs/production-configuration.md:14` and `docs/commercial-playbook.md:7,9` still say $500/week; open PR #1072 corrects them. The Specialist Stripe price is not verified. |
| Early access: everything free, Intelligent features for every business, no plan sold | Production verified | `internal/domain/early_access.go:6`; `entitlement.go:155-156`; `api/handlers/billing.go:103`; public pricing checked in a browser on production at 03:36Z 17 Dec (#776) | Turning it off is a founder decision. |
| Buying a plan: manual order, invoice and admin activation (`/billing/order`, `/admin/billing`), or Stripe card subscription and webhook (`/billing/checkout`, `/stripe/webhook`) | Implemented | `main.go:1120-1146`; `api/handlers/billing.go:412-432`; `internal/billing/stripe.go`; tests `cmd/myapp/billing_test.go`, `internal/billing/stripe_test.go` | New orders and checkouts are refused in production during early access (`billing.go:103`). Automated Stripe billing stays off by founder decision (`AGENTS.md:39`); `STRIPE_*` settings not recorded; #141 open. The order, invoice, payment and activation path was never run on production (#776, 03:36Z 17 Dec). |
| Specialist orders at $690/week per location; partial payments and refunds for plan orders | Under implementation | Draft PR #979 (needs founder approval); PR #1014 (#938), green, held for the #46 restore drill (#776, 03:00Z 18 Dec) | Public copy on `main` says Specialist is not available yet (#776, 03:36Z 17 Dec). |
| AI spending caps and the owner's AI-use meter on `/billing` | Deployed (switch state unverified) | PR #982 (#905), migration `202612170300_ai_spend`; `internal/aispend`; emergency stop `AI_SPEND_KILL=1` (#776, 03:47Z 17 Dec) | Cap values are placeholders until the founder sets them (same comment). Only reachable when Aum is on. |
| Launch offer (first-year start fee) | Deprecated | Retired 16 Dec (#690): `internal/services/billing_service.go:475` places new orders with `LaunchOffer: false`; test `cmd/myapp/launch_offer_test.go:22,76,100`; `AGENTS.md:39` | Code paths remain so existing launch-offer orders keep their terms (`internal/repository/subscription_repo.go:198-212`). |

## 10. Aum assistant, AI tools and business memory

| Capability | Status | Evidence | Gaps / not verified |
|---|---|---|---|
| Ask Aum command bar, product and supplier-invoice photo reading, field help, and the website helper on public pages | Deployed (switch state unverified) | `main.go:625`, `637-648`, `927-928`, `1011`, `1027-1028`; guide needs `AUM_GUIDE` not `off` (`internal/render/renderer.go:2149`), helper needs `PUBLIC_ASSISTANT` not `off` (`api/templates.go:29`); fallback tests PR #947 (#899); error states PR #1037 (#906) in Train 4 | `ANTHROPIC_API_KEY` in production not recorded (#916). #900 reopened; #902, #906 open. |
| Typed Aum tools through one durable executor: record_sale, sale_draft_status, reorder_list, expense_review, recall_context, propose_memory (`POST /assistant/tools/{tool}`) | Deployed (switch state unverified) | `main.go:944-968`; `cmd/myapp/aum_registry.go:16-25`; plan checked at every dispatch (#911, PR #1008); typed input checks PR #1009 (#909) in Train 8 | #961 (three more tools onto the executor) is PR #996, a Train 9 candidate. |
| Multi-step objectives with approvals, resumed after restarts, with step evidence and refusal records | Deployed (switch state unverified) | `main.go:169`, `984-990`; PR #855 (#641), run 49718778140 (#776, 04:47Z 16 Dec); PRs #1033 (#918) and #1029 (#915) in Train 7, migrations `202612172040`, `202612172100`, run 50203705951 | #916 asks for the key on Fly and clean logs; not done. |
| Aum sessions: start from plain words, pause and resume, emailed notices, recurring scheduled runs (`/aum/sessions`) | Deployed (switch state unverified) | `main.go:181`, `186`, `1006-1010`; PRs #971 (#969) and #1034 (#647) in Train 4; #1036 (#952) and #1006 (#954) in Train 6, run 50186198944 | #969, #953 and #954 reopened as not verified on production (#776, 00:04Z 18 Dec); #951 also lacks its browser test; #647 open. |
| Business memory (`/aum/memory`) and saved Ask Aum conversations with retention | Deployed (switch state unverified) | `main.go:190`, `1013-1019`; PR #879 (#642) in Train 5, migration `202612172200_aum_memory`; PR #1024 (#903) in Train 2 | #642, #903, #904, #907 open. |
| Routine tool tier under standing delegation | Under implementation | Draft PR #844 (#695) | It registers no tool (#776, 05:07Z 18 Dec). |
| Autonomous marketing, digital workplace, Aum Influencer handoff ("specialist handoff" in #650), outcome ledger, exception-only dashboard | Planned | #645, #646, #650, #652, #653, #696 (milestone 4 · Aum) | No code on `main` for these programs. |

## 11. Custom domains (D08)

| Capability | Status | Evidence | Gaps / not verified |
|---|---|---|---|
| "Your domain" page for shop owners (`/online-store/domain`) | Deployed | `main.go:693-696`; PR #1068 (#1057), run 50221440385 | With the switch off it shows a "coming soon, use URL forwarding" page (#776, 04:17Z 18 Dec). No recorded check of the page on production. |
| Serving a shop on its owner's domain: ownership check, certificates, plan-gated serving | Implemented | `cmd/myapp/custom_domains.go:21`; `main.go:235`, `422-425`; `internal/customdomain`, `internal/flycerts`; PRs #1066, #1068; hardening PR #1071 (`59b8c84`) | Off in production (`CUSTOM_DOMAINS_ENABLED`, #776 04:17Z 18 Dec). #1071's deploy (run 50231021219) was in progress at 05:17Z. #1058 review sign-off, #1059 staging proof and #1060 founder token and test domain open. |

## 12. Staff, schedules, time clock and payroll

| Capability | Status | Evidence | Gaps / not verified |
|---|---|---|---|
| Staff records, time clock, timesheets, shift schedule (publish, copy), tasks, checklists, handoffs, My day, shift and staff review | Deployed | `main.go:712-786`, `1189-1198`; `internal/services/timeclock_service.go`, `schedule_service.go`; tests `cmd/myapp/staff_edit_test.go`, `checklists_test.go`, `handoffs_test.go`, `myday_test.go` | No production check. #430 open. |
| Payroll pay runs with a pay-period lock | Deployed | `main.go:1088-1089`; `internal/repository/pay_period_lock.go`; PR #787 (#541 race fix); test `cmd/myapp/pay_run_lock_test.go` | #541 and #582 open. No production check. |
| Staff SSN entry and display | Deprecated | Staff forms ignore SSN inputs and never send them back or store them: `cmd/myapp/staff_edit_test.go:20,91-106` | Legacy SSN columns still exist (same test, line 111). #156 (key rotation for stored SSNs) is still open and may be obsolete. |

## 13. Books and accounting

| Capability | Status | Evidence | Gaps / not verified |
|---|---|---|---|
| Ledger: entries, CSV, close and reopen books through a date | Deployed | `main.go:1071-1076`; `api/handlers/ledger.go:55-76`; `internal/accounting/lock.go` (#587) | #587 open. |
| Sales, invoices, payments, payroll and purchases post to the ledger, including cost of goods | Deployed | `internal/accounting` (`post.go`, `sale.go`, `settlement.go`); `internal/repository/pos_journal.go`, `invoice_payment_journal.go`; invoiced orders post cost PR #884 (#590); test `internal/repository/books_full_month_test.go` | Milestone 3 · Books has 25 open issues; #590 open. |
| Accountant CSV export (`/executive/export.csv`) | Deployed (switch state unverified) | `main.go:1051-1068` (#419); test `cmd/myapp/accountant_export_test.go` | `ACCOUNTANT_EXPORT_DISABLED` not recorded. |
| Financial statements, bank reconciliation, fixed assets | Planned | #455, #456, #588 (milestone 3 · Books) | No statement, reconciliation or asset code on `main`. |

## 14. Rewards

| Capability | Status | Evidence | Gaps / not verified |
|---|---|---|---|
| Member loyalty points, direct referrals and affiliate program | Planned | Epic #370 and #372-#385 (milestone 6 · Later); `docs/rewards/README.md` says "documentation only" and no offer is approved | No Go code mentions rewards on `main`. Needs counsel and owner approval records before #372 may enable anything. |

## 15. Email

| Capability | Status | Evidence | Gaps / not verified |
|---|---|---|---|
| Transactional email over SMTP (sign-in links, invitations, invoices, pickup updates, Aum notices) and the daily digest with notification settings | Deployed (switch state unverified) | `internal/mail`, `internal/digest`; senders wired at `main.go:186`, `193-194`, `200-206`, `223-224`; `/notifications` at `main.go:1096` | SMTP settings in production are not recorded. SPF, DKIM and DMARC (#40) open. No delivery test recorded. #843 open. |
| Trial reminder and follow-up emails | Implemented | `main.go:210-219`; `internal/lifecycle` | Not started in production: skipped while early access is on (`main.go:217`). |

## 16. Backups and restore

| Capability | Status | Evidence | Gaps / not verified |
|---|---|---|---|
| Restore drill (copy a production snapshot to a scratch database and compare) | Implemented | `.github/workflows/restore-drill.yml` (PR #1041, Train 7); `docs/database-recovery.md` | Never run: the workflow has no runs. Needs the founder's `FLY_RESTORE_DRILL_TOKEN` (#46, #1073). Until it passes, #1014 and #1019 are held. |
| Managed Postgres with point-in-time recovery | Planned | #606 (milestone 2 · Launch Ready) | No change on `main`. |

## 17. Monitoring

| Capability | Status | Evidence | Gaps / not verified |
|---|---|---|---|
| Health and readiness endpoints, uptime probe every 10 minutes, smoke check after every deploy with automatic rollback | Production verified | `main.go:461-475`; `.github/workflows/uptime.yml:4-20` (run 50229592830 success, 05:06Z 18 Dec); `internal/smoke/smoke.go:40-62`; "PASS readiness" on every train and `/readyz` answering `ok` from outside (#776, 19:53Z and 21:04Z 17 Dec, 03:00Z 18 Dec) | Public endpoints only. The three signed-in smoke checks are UNVERIFIED on every deploy (`SMOKE_SESSION`, `SMOKE_ADMIN_SESSION` unset; #613, #1073). |
| Error alerts by email and Aum worker stall alerts | Deployed (switch state unverified) | `main.go:53-54`, `172-180`, `259`; `internal/alerts` with tests | `ALERT_EMAILS` and one delivery test need Fly access (#776, 16:46Z 15 Dec); #45 open. |
| Monthly operations routine | Implemented | `.github/workflows/monthly-ops.yml` (monthly schedule); `docs/operations-routine.md` | No run reviewed here; #614 open. |

## 18. Staging

| Capability | Status | Evidence | Gaps / not verified |
|---|---|---|---|
| Staging app with its own database; merges deploy there first | Implemented | `.github/workflows/ci.yml:54-65`; `fly.staging.toml`; `internal/config/staging.go`; PR #716 (#612) | Off: the job runs only when the repository variable `STAGING_ENABLED` is true, and staging was skipped on Train 1 (#776, 23:13Z 17 Dec). The manual staging workflow has no runs. #612 open. |

## Customer accepted

**No capability is customer accepted.** No record names a real customer who used and accepted any capability:
- Founder Executive Order 016 classifies every store in production as development, demonstration or test (#776, 22:11Z 17 Dec), and the Pro handover records no customer-accepted delivery for any train (#776, 23:13Z 17 Dec).
- The mobile storefront acceptance run #898 is "awaiting customer participation" (#776, 03:39Z 17 Dec); the store pilots #942 and #943 are open.
- No business is verified as paying: C1 (#944, 5 paying businesses) is open, and early access sells no plan.

## Not verified

These are the checks that would move rows up. None of them has been done.

1. **Signed-in production checks.** `SMOKE_SESSION` and `SMOKE_ADMIN_SESSION` are not set, so no signed-in page has a recorded production check. 14 issues wait on this: #936, #939, #980, #951, #900, #925, #926, #927, #929, #953, #969, #954, #973 and #870 (#776, 00:04Z and 03:00Z 18 Dec).
2. **Production settings that are not recorded:** `ANTHROPIC_API_KEY` (every Aum row), `PUBLIC_ASSISTANT`, `AUM_GUIDE`, SMTP settings and `MAIL_FROM` (every email row), `ALERT_EMAILS`, `STORE_PIN_KEY`, `PICKUP_EXPIRY_DISABLED`, `ACCOUNTANT_EXPORT_DISABLED`, AI cap values and the `STRIPE_*` keys. `STOREFRONT_ORDERS_ENABLED` is inferred as on from the checkout page seen at 02:59Z 17 Dec, not from a recorded setting.
3. **Sign-up through first sale on production.** Never run by a recorded check; the five-minute target (#537) is measured only in tests.
4. **An online pickup order placed on production.** Never done (#898).
5. **Plan order, invoice, payment and activation on production.** Never done; blocked while early access is on.
6. **Email delivery.** No delivery test recorded; SPF, DKIM and DMARC open (#40).
7. **Restore drill.** Never run (#46); founder token needed (#1073).
8. **Staging.** Not created or enabled (#612).
9. **Custom domain hardening (#1071).** Its deploy was still running at 05:17Z 18 Dec; the feature stays off.
10. **Customer acceptance.** None for any capability.

**Discrepancies found while compiling this register**
- `docs/production-configuration.md:14` and `docs/commercial-playbook.md` on `main` still give Specialist as $500/week; code and `AGENTS.md:39` say $690/week per location, the authoritative price. Open PR #1072 corrects the documents.
- Issue #156 (key rotation for stored SSNs) is open although SSN entry is retired; its scope should be restated as handling the legacy stored values, or closed.
- Issue #1060 and similar owner-decision issues are listed under milestones; they are founder actions, now gathered on #1073.
