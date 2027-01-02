# Roles and permissions

What the code enforces on 18 Dec 2026, read from `internal/domain/account.go`, the handlers and services that call it, and `internal/aum`. It records no intentions: a capability appears only where a check exists. Route-by-route tenant tests are in [tenant-isolation-audit.md](tenant-isolation-audit.md).

## The roles

| Role | Where it comes from | Notes |
|---|---|---|
| Owner | `domain.RoleOwner` (`internal/domain/account.go:35`), stored per workspace in `workspace_members` | The person who created the business. Cannot be removed or changed from the team page (`api/handlers/team.go:123`) |
| Admin | `domain.RoleAdmin` (`account.go:36`) | Invited by an owner |
| Member | `domain.RoleMember` (`account.go:37`) | Invited by an owner or admin. A store-device PIN session also runs as a member (`internal/repository/store_repo.go:283`) |
| Accountant | `domain.RoleAccountant` | An outside accountant an owner invited (#1537). Reads the books; see [Accountant](#accountant) |
| Store PIN session | `Account.StoreStaffID` is set; `IsStore()` is true (`account.go:81`) | A staff member signed in with a PIN on a shared store device. It has a name but no user ID |
| Platform admin | An email listed in `ADMIN_EMAILS` (`internal/services/billing_service.go:140`, `feedback_service.go:59`) | AumKeeper staff. Not a workspace role: it is checked by email, apart from any role, and the account needs no business (see [Platform admin](#platform-admin)) |
| Aum Influencer (Aum grant) | `aum.RoleSpecialist` (`internal/aum/registry.go:73`); the stored value stays `specialist` | A professional outside the business (an accountant, developer, consultant and so on) who runs named Aum tools under an owner's grant (see below). Not a member. Called "specialist" in code and in records before 20 Dec 2026 ([aum-influencer.md](aum-influencer.md)) |

`Specialist` remains the name of a paid plan tier (`domain.TierSpecialist`, $690/week per location); the Aum Influencer rename (#1196) does not change it. The plan tier decides which features a business has (`internal/domain/entitlement.go:37-39`); it grants no role.

`CanChangeFinance` is described in the table below. The account type has six other permission methods: `CanManageTeam` (`account.go:88`), `CanManagePay` (`:94`) and `CanGiveDiscounts` (`:85`) are all true for an owner or admin with a workspace and false for everyone else; `NeedsTwoFactorSetup` (`:69`) applies to owners, admins and accountants; `AllowsAum` (`:76`) is true only when the business's plan includes Aum, and fails closed; `IsStore` (`:81`) marks a PIN sign-in on a store device. Most "manager" checks in handlers are `CanManageTeam`.

## Role by capability

"Yes" means the code allows it; "no" means the code refuses it. Platform admin and Aum Influencer are described after the table.

| Capability | Owner | Admin | Member | Store PIN | Enforced in |
|---|---|---|---|---|---|
| Invite people | admins, members and accountants | members only | no | no | `InviteRolesFor`, `internal/services/team_service.go:38-47` |
| Remove people | admins, members and accountants | members only | no | no | `team_service.go:165`; `internal/repository/team_repo.go:46-48`; `api/handlers/team.go:126` |
| Change someone's role | yes | no | no | no | `team.go:127`; `team_repo.go:46-48` |
| See wages, dependents and payroll | yes | yes | no | no | `CanManagePay`, `account.go:94`; `api/handlers/staff_form.go:30`, `timesheet.go:161`, `staff_review.go:44` |
| Give discounts, sell without sales tax | yes | yes | no | no | `CanGiveDiscounts` in `account.go` |
| See and change Business settings, the tax rate on New sale included (#1535). An accountant: [below](#accountant) | yes | only if an owner allowed them | no | no | `CanChangeFinance` in `account.go`; again at every save in `financeActor`, `internal/repository/finance_repo.go` |
| Add, change and retire tax categories (#1536) | yes | only if an owner allowed them | no | no | as above; `FinanceRepository.SaveTaxCategory` |
| Choose a product's tax category | yes | yes | no | no | like its price: `ErrPricesLocked` in `product_service.go` |
| Choose which admins and accountants may change Business settings | yes | no | no | no | `FinanceRepository.SetAccess` |
| Export the business's data (payroll follows the payroll page; audit history, books closing, decisions, support access and menu price sources are in the owner's ZIP only) | yes | yes | no | no | `api/handlers/data.go`, `internal/repository/workspace_data_export.go` |
| Download the accountant export | yes | yes | no | no | `api/handlers/accountant_export.go:40` |
| Delete the business | yes | no | no | no | `data.go:128,160` |
| Open the cash drawer manager page | yes | yes | no | no | `api/handlers/cash_drawer.go:39`, `cash_opening.go:41` |
| Confirm the opening-cash adjustment | yes | no | no | no | `cash_opening.go:55` |
| Make owner decisions (approve or reject recommendations) | yes | no | no | no | `api/handlers/owner_decision.go:24` |
| Open the support access page | yes | no | no | no | `api/handlers/support_access.go:29` |
| Confirm answers about the store that AumKeeper staff estimated (routines) | yes | no | no | no | `internal/services/support_routines.go` (`ConfirmEstimates`) |
| Turn the two-factor requirement on or off | yes | no | no | no | `internal/services/two_factor_service.go:275` |
| Grant or revoke an Aum Influencer's Aum access | yes | no | no | no | `internal/aum/grants.go` (`GrantAccess`, `RevokeAccess`, `Grants`) |
| Create, end or rate an Aum Influencer assignment | yes | no | no | no | `internal/aum/assignments.go` (`manager`), `api/handlers/assignments.go` (#1212) |
| See assignments; confirm or dispute delivered work | yes | yes | no | no | the same (#1213) |
| Set Aum's standing delegation policy | yes | no | no | no | `internal/services/delegation_service.go:41-42` |
| Online store settings, publishing and Store Studio | yes | yes | no | no | `api/handlers/merchant_publishing.go:22`, `store_studio.go:107`, `store_studio_hero.go:40` |
| Set or remove a product's age limit (18 or 21 and over; restricted products are sold in store only, #1166) | yes | yes | no | no | `api/handlers/product_detail.go` (`saveAge`, `canPrice`) |
| Custom domain settings | yes | yes | no | no | `api/handlers/domain_settings.go:174`. Adding a domain also needs the Intelligent or Specialist tier; Free gets none (`customDomainAllowed`, `domain_settings.go:90`; on `main` since #1071, `domain.CustomDomainAllowed` in `internal/domain/entitlement.go`) |
| Count stock, name new barcodes and count again what wasn't sure (#458). Nothing changes until an owner or admin posts it, and a member isn't shown what is expected there | yes | yes | yes | no | `mayCount`, `staffMay`, `api/handlers/stock_count_staff.go` |
| Check, post, leave out, undo or import a stock count | yes | yes | no | no | `staffMay`, `api/handlers/stock_count_staff.go`; `ServeHTTP`, `stock_count.go` |
| Purchasing, pricing check, invoice management | yes | yes | no | no | `purchasing.go:85`, `pricing_check.go:53`, `invoices.go:540`; purchase orders also check the role in `internal/repository/purchase_orders.go:177` |
| Import products from a spreadsheet or a Shopify or Square export (preview, commit, sample file) | yes | yes | no | no | `CanManageTeam`, `api/handlers/import_products.go:34` (#1285) |
| Work on any task | yes | yes | only tasks assigned to their own staff record | only their own tasks | `TaskService.MayWork`, `internal/services/task_edit.go:36-47` |
| Park and record sales, confirm an Aum sale draft | yes | yes | yes | no | `api/handlers/parked_sales.go:41`, `assistant.go:184`; `internal/services/assistant_drafts.go:289` |
| Read someone else's sale draft | yes | yes | only their own | no | `assistant_drafts.go:527` |
| Use Ask Aum and Aum sessions | if the plan includes Aum | if the plan includes Aum | if the plan includes Aum | no | `api/handlers/assistant.go:64`, `aum_sessions.go:122`; `Account.AllowsAum`, `account.go:76` |
| My Day, own clock-in, checklist ticks, own tasks and comments | yes | yes | yes | yes | PIN sessions are limited to the routes in `api/handlers/store_session.go:28-38`; everything else is refused |

A block on saving applies to every role: `RequireWritable` redirects writes when the workspace subscription is read-only (`api/handlers/session.go:152`), but the current code never reaches that state (`internal/domain/subscription.go`, `Access`).

## Accountant

Only an owner can invite an accountant, cancel the invitation or remove them, on Team. An accountant is refused everywhere except the routes in `accountantRoutes` (`api/handlers/accountant_access.go`). `requireWorkspace` checks that list before any handler runs, so **a new route is closed to accountants until someone adds it there**. A role the running release doesn't know is refused everywhere.

| An accountant can | An accountant can't |
|---|---|
| Read Reports, tax by rate included, and download its sales and payments files | See payroll, wages, staff, the timesheet or hours worked. The ledger shows a pay run as one total |
| Read the ledger, its CSV, the cash drawer and the opening cash page | Export all the data (it holds staff and customer records) |
| Read orders, receipts, invoices and invoice PDFs, with the customer details on them | Open customers, products, tasks, support, Team, Billing, the online store or a customer statement |
| Read purchase orders, supplier bills and what is owed | Sell, refund, record a payment, or change any record |
| Read Business settings and the tax categories, try the example and download the summary | Use Aum, or a store PIN (that is a staff member's) |
| Change Business settings, only while an owner allows it there | Allow anyone else |
| Set up two-factor sign-in. It is required of them when the business requires it | Require it of others |

- **One business per email address.** An address can belong to one business for now ([#468](https://github.com/aumbhinc/aumkeeper/issues/468)). An accountant who has their own business here, or serves two clients here, needs another address for each. The invitation is refused and nothing about their own business changes.
- **Ending access.** The role is read from the database on every request, and removing someone ends their sessions. Giving them another role takes away the permission to change settings.
- **History.** The audit history says "accountant invitation" and "accountant role". Business settings' own history gives the role `accountant` for each change they make.
- **Test.** `TestAccountantRoutes` tries every registered route and method. It fails when a route is missing from `cmd/myapp/testdata/accountant_routes.txt`.
- **Releases.** A release from before `roleMayOpen` treats an accountant as a member, who can sell and see customers and staff. So `roleMayOpen` must be live before the first accountant is invited, and such a release must not be brought back while a business has one. The migration's down file refuses then.

## Platform admin

A signed-in user whose email is in `ADMIN_EMAILS` can open the platform pages. This is not a workspace role and nothing in the database records it: the list is read from the environment when the app starts (`newBillingService`, `cmd/myapp/main.go:1253`), trimmed and lower-cased (`internal/services/billing_service.go:84-89`). Each page checks the email itself on every request, and anyone else gets a 404:

- `/admin` overview, users, growth counts and CSV exports: `api/handlers/admin.go:50`.
- In-person order activation under `/admin/billing`: `api/handlers/billing.go:427`.
- The feedback inbox at `/admin/feedback`: `api/handlers/feedback.go:40`.
- The pricing notice at `/admin/pricing-notice`: `api/handlers/pricing_notice.go:80`.
- Headquarters at `/admin/hq` (#1144): AumKeeper's own programs, milestones and issues with a status on each, read-only. Same email check as the overview (`AdminHandler.ServeHTTP`); the page is `api/handlers/admin_hq.go`. It makes no database query: the rows are `internal/hq/register.json`, a file built into the app, which does not update itself. It shows no business's records. An account that also belongs to a business is offered that one business; nobody is offered any other.
- Customer stores at `/admin/prospects`: create a private, unclaimed business, preview it, edit it, email its owner a single-use claim link, revoke the link (`api/handlers/admin_prospects.go:49`). The owner takes it over at `/claim/{token}` (`api/handlers/owner_claim.go`).

**No business needed (#889).** These routes sit behind `RequireWorkspaceOrPlatformAdmin` (`api/handlers/session.go:65`; `staffPages`, `cmd/myapp/main.go:626`). A platform admin who owns no business is let through to them, and lands on `/admin` after signing in (`nextStep`, `api/handlers/onboarding.go:478`). No other page opens for such an account: each one needs a business and sends it back to `/admin`. `/onboarding` still opens if asked for, with a notice that the form creates a real business. Someone with no business who is not a platform admin is sent to `/onboarding` from every page, as before.

**Where the links are.** A platform admin who also has a business sees "Platform admin" and "Customer stores" in the dashboard menu and the app side menu. The menus read `Account.PlatformAdmin` (`internal/domain/account.go:64`), which `OnboardingService.staff` sets from the same email check (`internal/services/onboarding_service.go:176`; wired at `cmd/myapp/main.go:404`). The flag decides what is shown and where sign-in lands. It admits nobody: the pages do that themselves.

**What it does not give.** A platform admin is a member of no business and opens no business's pages or records. Staff can preview and edit a customer store only while it is unclaimed. Once its owner claims it, `/admin/prospects/{id}` answers 404 for it unless the owner grants scoped, expiring support access (`api/handlers/support_access.go:29`, #870). The `design` scope (#1403) lets staff save a Store Studio draft at `/admin/prospects/{id}/design`; only the business's owner or admins can publish it. The `routines` scope (#1683) lets staff enter a store's answers and times as estimates and prepare a set of routines as drafts at `/admin/prospects/{id}/routines`; only the owner confirms the estimates and turns routines on, and staff can save nothing while a routine is on or paused. On an owner questionnaire (#1570) staff see the answers and photos its owner sent, after the consent shown there, and what a live store already shows everyone; they can't answer it or put an answer on the store.

**Sign-in.** A platform admin signs in like everyone, with a link emailed to the address, so whoever controls that mailbox controls the account. Two-factor sign-in (`/account/two-factor`) is mounted with `staffPages` too (#1118), so an administrator account with no business can turn it on, get recovery codes, and turn it off, exactly as an account with a business does (`api/handlers/two_factor.go:116`). Once it is on, a sign-in by emailed link waits for an authenticator or recovery code before `/admin` opens. Turn it on for the new administrator address before the previous address is taken out of `ADMIN_EMAILS`, and keep two-step verification on the mailbox as well. Nobody else gains the page: someone with no business who is not a platform admin is still sent to `/onboarding`. `TestPlatformAdminTwoFactor` (`cmd/myapp/platform_admin_two_factor_test.go`) covers it.

`TestPlatformAdminWithoutBusiness` (`cmd/myapp/platform_admin_test.go`) drives all of this through the real router: first sign-in by emailed link, every staff page, create, private preview, invitation, single-use claim, and the 404s and redirects for everyone else.

### Changing the platform administrator

Who is a platform admin is production configuration: the `ADMIN_EMAILS` secret of the Fly app named in `fly.toml`. Only someone with access to that Fly app can change it. No page, workflow or agent session can. Do it in this order, so nobody is locked out and the old address loses access only after the new one is proven:

1. **Add the new address; keep the old one.** `fly secrets set ADMIN_EMAILS="<old address>,<new address>" -a aumkeeper-icy-smoke-5765`. Fly restarts the app's machines with the new value. Do not write the addresses in issues, commits or logs.
2. **Verify the new address.** In a private browser window, sign in at https://aumkeeper.com with the new address. The sign-in link arrives in that mailbox, which is the proof that you own it. An address with no business lands on `/admin`. Check three things: the page says "Platform administrator addresses set (ADMIN_EMAILS): 2", "Customer stores" opens `/admin/prospects`, and a store's private preview opens.
3. **Only then remove the old address.** `fly secrets set ADMIN_EMAILS="<new address>" -a aumkeeper-icy-smoke-5765`.
4. **Check the result.** The new address still opens `/admin`, which now says 1. The old address gets a 404 on `/admin` and still opens its own business.

The page shows a count and never the addresses, so each step can be checked without exposing them. The count also appears on `/admin/pricing-notice`.

What the change does not touch:

- **Who owns a business.** Ownership is a row in `workspace_members` for the person's user record. `ADMIN_EMAILS` is not involved. An address taken out of the list keeps its business, its role, its data and its sign-in exactly as they were; the test above checks this.
- **Other addresses.** `SALES_EMAIL`, `SUPPORT_EMAIL`, `FEEDBACK_EMAIL` and `MAIL_FROM` are separate settings ([environment-variables.md](environment-variables.md)) and stay as they are. One thing follows the list: while `ALERT_EMAILS` is unset, error alerts go to `ADMIN_EMAILS` (`cmd/myapp/main.go:54`, [monitoring.md](monitoring.md)).
- **The deploy check.** `SMOKE_ADMIN_SESSION`, if set, is the session of an address that must stay in `ADMIN_EMAILS` ([deploy-smoke.md](deploy-smoke.md)). Keep that address in the list or renew the secret.

If the list is ever emptied or mistyped, nobody is a platform admin until it is set again. Businesses are not affected, and the same command fixes it.

## How Aum authorizes

Every Aum tool run goes through `Executor.dispatch` (`internal/aum/executor.go:314-340`), which reads the person's role from the database each time, never from the session or the model:

1. **Membership.** A member's role comes from `workspace_members`. A non-member needs a live, unexpired owner grant that names the tool.
2. **Role.** A member's role must pass the tool's `Authorize` function. An Aum Influencer may run only tools marked `Specialists: true`.
3. **Plan.** The business's plan must include Aum now; with no plan check configured the run is refused (`executor.go:343-350`).

| Tool | Tier | Owner | Admin | Member | Aum Influencer with grant | Defined in |
|---|---|---|---|---|---|---|
| `recall_business_context` | read | yes | yes | yes | no | `internal/aum/context_tools.go:63,120` |
| `propose_memory` | draft | yes | yes | yes | no | `context_tools.go:145` |
| `record_sale` | draft | yes | yes | yes | yes | `internal/aum/sale_tools.go:68-76` |
| `sale_draft_status` | read | yes | yes | yes | yes | `sale_tools.go:125` |
| `reorder_list` | read | yes, with costs | yes, with costs | yes, without costs | no | `internal/aum/stock_tools.go:79,98` |
| `expense_review` | read | yes | yes | no | no | `internal/aum/expense_tools.go:85-92` |

Other Aum rules:

- An Aum Influencer's grant names 1 to 32 tools, lasts at most 30 days (`MaxGrant`, `internal/aum/grants.go:19`), cannot be given to the owner who grants it, and can only name tools that accept them (`Specialists: true`, `checkGrant` in `grants.go`). An accepted assignment issues such a grant and ending it revokes it (#1212).
- An Aum Influencer sees only their own requests; a member sees their own; an owner or admin sees any in the workspace (`executor.go:296-305`).
- `ActionPolicy.Authorize` (`internal/assistant/delegation.go:37`) decides whether Aum may act without asking. High-authority kinds always go to the owner for approval. Otherwise the owner's standing policy must cover the action. Aum cannot create or widen that policy: only an owner account can (`delegation_service.go:41-42`).

## Not established from the repository

- Which email addresses are platform admins in production, and which businesses have Aum Influencer grants. That is production data. The count of platform admin addresses is on `/admin`; the addresses are in the Fly secret only.
- The full list of every handler check. This page covers the methods on `Account`, the role constants and the role checks found by searching `internal/`, `api/` and `cmd/` for them on 18 Dec 2026; a handler that authorizes some other way would be missed. The tenant matrix test (`TestRoleMatrix`, `cmd/myapp/role_matrix_test.go`) is the executable record.
