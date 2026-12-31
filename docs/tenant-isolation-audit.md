# Tenant isolation release audit

Tracking: #140. Status: initial route inventory only; not a security signoff.

## Verified route wiring in main
- Dashboard, products, customers, orders, invoices, staff, timeclock, tasks, task media, payroll, ledger, executive, team and merchant storefront settings use RequireWorkspace and RequireWritable via protect (staff edit wiring requires separate review).
- Billing, admin overview/export, admin billing and feedback use RequireWorkspace; verify handler-level role and platform-admin checks separately.
- Auth, onboarding, invite, public shop/cart/checkout and Stripe webhook have distinct trust boundaries. Verify each independently; the public checkout preview is `GET /shop/{slug}/cart/checkout`, and `POST /shop/{slug}/cart/checkout` is registered only when `STOREFRONT_ORDERS_ENABLED=true` and `CHECKOUT_SIGNING_KEY` is at least 32 bytes (`cmd/myapp/main.go:454-455,587`).

## Required regression matrix
| Boundary | Required negative test |
|---|---|
| Tenant A vs B | A cannot read, edit, delete or export B records using guessed IDs |
| Staff roles | Staff cannot manage billing, roles, sensitive costs or payroll without permission |
| Public commerce | Disabled storefronts and unpublished products cannot be accessed; cart cannot cross tenants |
| Public checkout submit (POST) | Cross-site submits are refused; a quote works only at the store that signed it and fails if tampered with (`TestGuestCheckoutReleaseGates`, `cmd/myapp/checkout_gates_test.go`) |
| Store Studio drafts | A draft is keyed by the session's workspace only; it is never shown on the live store or to another workspace until published (`TestStudioDraftIsPrivateAndValidated`) |
| Store Studio publishing | Publish binds to the reviewed draft revision; versions and rollback are scoped to the session's workspace; publish and rollback never change products, stock or orders (`TestStorefrontPublishAndRollback`) |
| Sessions and invites | Expired/replayed tokens and unauthorized workspace switching fail closed |
| Platform admin | Ordinary tenant owners cannot access platform administration or CSV exports |
| Billing webhook | Invalid signatures and replayed events cannot alter entitlements |
| PDFs and media | Direct IDs cannot bypass workspace and role checks |
| Mutations | Cross-origin requests and read-only accounts cannot mutate protected data |
| Custom domains (#1061; code signed off on #1058, flag off until the staging proof in #1059) | A second workspace cannot add or take over a hostname held by another (`ErrTaken`); removing frees it; `X-Forwarded-Host` never selects a shop; unknown, pending and removed hosts return 404; domain list, remove and status are scoped to the session's workspace. Tests: `TestStorefrontDomainsIntegration` (`internal/repository/storefront_domains_integration_test.go`, `ErrTaken`), `TestStorefrontCustomHostRouting` (`cmd/myapp/storefront_custom_hosts_test.go`, host routing and `X-Forwarded-Host`), `TestDomainSettingsOwnWorkspaceOnly`, `TestDomainSettingsManagerOnly`, `TestDomainSettingsFreePlanRefused` and `TestDomainSettingsCrossOrigin` (`api/handlers/domain_settings_test.go`); #1071 (merged to `main` 18 Dec 2026) added `TestCheckOneHostnameProvenByAnotherShop` (`internal/customdomain/verify/verify_test.go`) and `TestCertCleaningStoreDeletesOnlyOwnedCertificates` (`cmd/myapp/custom_domains_test.go`). Independent reviews on #1058 (18 Dec 2026): the first, on #1068, found gaps that #1071 fixed; the re-review of #1071 and its follow-up (05:03Z) found no activation-blocking defects, with non-blocking items left open. Accepted on #1058 (18 Dec 2026, Executive Order 018-C) after CI and production deploy of `59b8c84` and a Postgres check of concurrent proofs and adds (one holder, one live domain per workspace, 20 rounds each). Live behaviour (HTTPS, checkout, removal, lapse) is proven on staging in #1059 before the flag is turned on |

Use two independent synthetic tenants, never production customer records. Assert both response denial and unchanged database state. Record test names and CI evidence for each row before closing #140. Route middleware alone does not prove repository isolation.

## Verified role matrix (#547)

`TestRoleMatrix` (`cmd/myapp/role_matrix_test.go`) drives the real router (`buildRoutes`) with one session per role on a real Postgres. It runs every read twice: during the trial, and after the trial ends. Every refused save is also checked in the database. Keep this table and the test in step.

Roles: **Owner**, **Admin** and **Member** of business A; **PIN**, a staff member signed in with a PIN on A's store device; **B**, the owner of business B using A's record IDs; and **Staff**, AumKeeper staff listed in `ADMIN_EMAILS`.

| Route (GET) | Owner | Admin | Member | PIN | B with A's IDs |
|---|---|---|---|---|---|
| `/ledger`, `/ledger?format=csv` | 200 | 200 | 403 | → My day | own ledger only |
| `/payroll` | 200 | 200 | 403 | → My day | — |
| `/timesheet`, `?format=csv` (hours, no pay) | 200 | 200 | 200 | → My day | — |
| `/timesheet/review`, `/staff/review` | 200 | 200 | 403 | → My day | — |
| `/cash-drawer` | 200 | 200 | 403 | → My day | — |
| `/cash-opening` | 200 | 200 (view only; confirming is 403) | 403 | → My day | — |
| `/data` | 200 | 200 | 200 | → My day | — |
| `/data/export.zip` | 200 | 200 | 403 | → My day | own data only (`TestExportAndDeleteBusiness`) |
| `/data/audit` | 200 | 403 | 403 | → My day | — |
| `/settings/business`, `/settings/business/tax-categories`, `/settings/business/summary`, `/settings/business/summary.csv` | 200 | 403 until an owner allows them (`TestBusinessSettingsPermissions`) | 403 | → My day | own business only |
| `/executive` | 200 | 200 | **403** (was 200) | → My day | own figures only |
| `/register-report`, `/register-report/sample.csv` (reads another register's report, saves nothing unless the owner keeps it, #1677) | 200 | 200 | 403 | → My day | own costs and expenses only |
| `/register-report/summary`, `/register-report/kept` (kept register reports, #1677) | 200 | 200 | 403 | → My day | own reports only; `/register-report/kept/{id}` is 404 (`TestKeepRegisterReport`) |
| `/executive/export.csv` | 200 | 200 | 403 | → My day | — |
| `/products/import`, `/products/import/{id}` (product files and what each did, #627) | 200 | 200 | 403 | → My day | own files only; another business's is 404 (`TestRecordRoutesStayInTheirBusiness`) |
| `/executive/tax` | 200 | 200 | 403 | → My day | own figures only |
| `/products/catalog.pdf` (no costs) | 200 | 200 | 200 | → My day | — |
| `/team`, `/billing`, `/invoices` | 200 | 200 | 200 | → My day | own records only |
| `/invoices/{id}.pdf`, `/orders/{id}/receipt` | 200 | 200 | 200 | → My day | 404 |
| `/assignments` (Aum Influencer assignments, #1212) | 200 | 200 | 404 | → My day | own only (`TestAssignmentRoutesAreClosedToEveryoneElse`) |
| `/customers/{id}/statement` | 200 | 200 | 403 | → My day | 404 |
| `/customers/{id}`, `/products/{id}` | 200 | 200 | 200 | → My day | 404 |
| `/admin`, `/admin/users`, `/admin/growth`, `/admin/ai-economics`, `/admin/hq`, `/admin/businesses.csv`, `/admin/billing`, `/admin/pricing-notice`, `/admin/feedback` | 404 | 404 | 404 | → My day | 404 (Staff: 200) |

Saves (POST), all checked against the database:

| Attempt | Result |
|---|---|
| Member: invite, change a role, remove someone | `/team?err=forbidden`, nothing changes |
| Member: billing portal, cancel a plan order | `/billing?err=forbidden` |
| Member: ledger add or delete, cash drawer, payroll, invoice reminders, delete the business | 403, nothing changes |
| Admin: demote or remove the owner | `/team?err=…`, owner unchanged |
| Admin: delete the business | 403 |
| PIN: ledger, team invite, delete business, billing, invoice payment, add customer | 403, nothing changes |
| B: record or remove a payment on A's invoice, void it, delete A's ledger entry, remove or demote A's people | refused, A's rows unchanged |

After the trial ends (`trial_ends_at` in the past, the complimentary month over, `domain.EarlyAccess` off as in tests) the business is on Free forever (#730, superseding the read-only state of #639): every read and download above gives the same answer as during the trial, for every role, and owner and admin saves (ledger add and delete, team invite, add customer, invoice payment add and remove, void, cash drawer, payroll) keep working; none is sent to `/dashboard?plan=ended`. Roles still apply: members are still refused ledger and cash-drawer saves. Billing stays reachable so the owner can subscribe, and the owner can still delete the business. Only Intelligent features (Aum) stop, on the server (`TestFreeForeverWithIntelligentFirstMonth`).

Gap found and fixed with this test: members could open `/executive`, which shows sales, gross profit (from costs), collections and outstanding invoices, none of which members see elsewhere. It is now owners and admins only, like the ledger, and the Reports menu item is hidden for members.

Fixed in #718: members could void unpaid invoices and remove recorded invoice payments, a money reversal that, for sales, only owners and admins may do. `/data/time-zone` accepting a change from the owner after the trial ends is no longer a gap: since #730 every save keeps working on Free.

## Background work after a role or plan change (#547)

Work that runs without a request reads the person's role when it runs, not when it was queued or when they signed in.

| Background work | Who it reaches or who may finish it | After demotion or removal | Test |
|---|---|---|---|
| Daily digest (overdue tasks, stock, overdue invoices) | current owners and admins | stops from the next run, including a digest waiting for a retry; a promoted member starts getting it; another business is unaffected | `TestBackgroundWorkFollowsRoleChanges` |
| Invitations a person sent | — | cancelled when they are demoted or removed | `TestTeamInvitations` (demotion) |
| Aum sale drafts waiting for approval | the approver; their role is reread inside the sale's transaction | refused; a draft whose author lost access can still be cancelled | `TestAssistantSaleDrafts` ("approval is bound to the person and their current role") |
| Aum delegated actions | the stored role decides, not the session; an allowance given earlier is not replayed | denied | `TestDelegationDecideChecksStoredRole`, `TestAuthorizePreflightFailureAfterAllowedKey` |
| Sale reversals | the role is reread and locked in the reversal's transaction | refused (`ErrReversalRole`) | `TestSaleReversalReconcilesFullRefund` (someone who is not an owner or admin there) |
| Aum objectives (#641) | the person who submitted it; role reread by the executor at every step, plan checked before every step | the next step is refused; an objective whose plan ended stops | `TestRemovedMemberStopsAtTheNextStep`, `TestPlanCheckedWhenEachStepRuns`, `TestAumObjectivesOverHTTP` |
| Aum business memory (#642) | shared memory: owners and admins write, every member reads; private memory: only its person, owners included; role reread on every call | access ends at once; a removed person's private memories stay unreadable until they are re-added or erased (`ForgetPerson`) | `TestMemoryCrossTenantIsolation`, `TestMemoryPrivateToPerson`, `TestMemoryRoles`, `TestAumMemoryOverHTTP` |
| Trial emails, reply-to on invoice reminders | the person who created the business (the owner, who can't be demoted or removed) | not affected by role changes | — |
| Pickup store alert | the store's contact email, else the owner, fixed when the order is placed | not affected by role changes | `TestPickupMailQueue` |

Open question for the owner (plan change, not a role gap): the daily digest goes only to businesses that are paying, retrying a payment or still in the trial (`DigestStore.Due`), so it stops when a trial ends without a plan, while automatic invoice reminders keep going on Free. Both predate #730. Whether each belongs to Free or to Intelligent's automation is undecided, so neither was changed here.

## Sessions, sign-in links and invitations (policy, #547 and #142)

There are no passwords. The one-time email link is how people sign in and how they recover access.

| Rule | Value | Test |
|---|---|---|
| A sign-in link works | once, within 30 minutes, after the person confirms (opening the link doesn't use it) | `TestSignInLinksAndSessions`, `TestOnboardingFlow` |
| Devices racing to use one link | exactly one session is created | `TestSignInLinksAndSessions` |
| Signing in | ends the person's other unused links | `TestSignInLinksAndSessions` (#715) |
| Sign-in emails | at most 5 per visitor (IP) every 15 minutes, plus a per-address cooldown and hourly and daily caps | `TestSignInLinksAndSessions`, `TestSignInLinkLimitsHoldUnderConcurrency` |
| A session lasts | 90 days without use; using it in its last 60 days renews it to 90 | `TestSignInLinksAndSessions` |
| An expired session | can't open pages or save; the person is sent to sign in | `TestSignInLinksAndSessions`, `TestRoleMatrix` |
| Signing out | deletes that session on the server; other devices stay signed in | `TestSignInLinksAndSessions` |
| Removal from a business, or deleting it | ends that person's sessions there (#707) | `session_business_pin_test.go` |
| An invitation | works once, before it expires; racing devices add the person once; someone who already has a business is refused and the invitation stays open | `TestInviteLinkExpiryAndRace`, `TestTeamInvitations` |
| A page left open after the session moved to another business | its writes are refused with 409 and nothing is saved: POST forms carry a hidden `_business` field and script writes an `X-AumKeeper-Business` header, both naming the business the page was rendered for (#841) | `TestBusinessBindingStopsBlankFormsCrossingBusinesses`, `TestOtherBusiness`, `TestBindForms` |
| A store PIN session | ends after 2 idle minutes, on Done, or when the PIN or device is removed; reaches only My day, the person's own tasks and today's checklists | `TestStoreLogin`, `TestRoleMatrix` |

Known limits: there is no "sign out of all devices" yet (#468).

Business binding, transition (#841): a write that names no business is let through and saves into the session's business, as before. That keeps pages opened before the deploy working, and posts that don't come from a rendered page (for example the store PIN pad before sign-in) are unaffected. Once one login can switch businesses (#468), a write with no binding from a signed-in page should be refused with a "reload the page" message; make that change with the switcher. Accepting an invitation adds the membership first and creates the session in a second step. If that step fails, the person is a member and signs in by email.
