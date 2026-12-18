# Roles and permissions

What the code enforces on 18 Dec 2026, read from `internal/domain/account.go`, the handlers and services that call it, and `internal/aum`. It records no intentions: a capability appears only where a check exists. Route-by-route tenant tests are in [tenant-isolation-audit.md](tenant-isolation-audit.md).

## The roles

| Role | Where it comes from | Notes |
|---|---|---|
| Owner | `domain.RoleOwner` (`internal/domain/account.go:35`), stored per workspace in `workspace_members` | The person who created the business. Cannot be removed or changed from the team page (`api/handlers/team.go:123`) |
| Admin | `domain.RoleAdmin` (`account.go:36`) | Invited by an owner |
| Member | `domain.RoleMember` (`account.go:37`) | Invited by an owner or admin. A store-device PIN session also runs as a member (`internal/repository/store_repo.go:283`) |
| Store PIN session | `Account.StoreStaffID` is set; `IsStore()` is true (`account.go:75`) | A staff member signed in with a PIN on a shared store device. It has a name but no user ID |
| Platform admin | An email listed in `ADMIN_EMAILS` (`internal/services/billing_service.go:140`, `feedback_service.go:59`) | AumKeeper staff. Not a workspace role: it is checked by email, apart from any role |
| Specialist (Aum grant) | `aum.RoleSpecialist` (`internal/aum/registry.go:73`) | A human outside the business who runs named Aum tools under an owner's grant (see below). Not a member |

`Specialist` is also the name of a paid plan tier (`domain.TierSpecialist`). The plan tier decides which features a business has (`internal/domain/entitlement.go:37-39`); it grants no role.

The account type has six permission methods: `CanManageTeam` (`account.go:82`), `CanManagePay` (`:88`) and `CanGiveDiscounts` (`:79`) are all true for an owner or admin with a workspace and false for everyone else; `NeedsTwoFactorSetup` (`:63`) applies to owners and admins; `AllowsAum` (`:70`) is true only when the business's plan includes Aum, and fails closed; `IsStore` (`:75`) marks a PIN sign-in on a store device. Most "manager" checks in handlers are `CanManageTeam`.

## Role by capability

"Yes" means the code allows it; "no" means the code refuses it. Platform admin and specialist are described after the table.

| Capability | Owner | Admin | Member | Store PIN | Enforced in |
|---|---|---|---|---|---|
| Invite people | admins and members | members only | no | no | `InviteRolesFor`, `internal/services/team_service.go:38-47` |
| Remove people | admins and members | members only | no | no | `team_service.go:165`; `internal/repository/team_repo.go:46-48`; `api/handlers/team.go:126` |
| Change someone's role | yes | no | no | no | `team.go:127`; `team_repo.go:46-48` |
| See wages, dependents and payroll | yes | yes | no | no | `CanManagePay`, `account.go:88`; `api/handlers/staff_form.go:30`, `timesheet.go:161`, `staff_review.go:44` |
| Give discounts, sell without sales tax, set the tax rate at the till | yes | yes | no | no | `CanGiveDiscounts`, `account.go:79` |
| Export the business's data | yes | yes | no | no | `api/handlers/data.go:91` |
| Download the accountant export | yes | yes | no | no | `api/handlers/accountant_export.go:40` |
| Delete the business | yes | no | no | no | `data.go:128,160` |
| Open the cash drawer manager page | yes | yes | no | no | `api/handlers/cash_drawer.go:39`, `cash_opening.go:41` |
| Confirm the opening-cash adjustment | yes | no | no | no | `cash_opening.go:55` |
| Make owner decisions (approve or reject recommendations) | yes | no | no | no | `api/handlers/owner_decision.go:24` |
| Open the support access page | yes | no | no | no | `api/handlers/support_access.go:29` |
| Turn the two-factor requirement on or off | yes | no | no | no | `internal/services/two_factor_service.go:275` |
| Grant or revoke a specialist's Aum access | yes | no | no | no | `internal/aum/grants.go:52,94,106` |
| Set Aum's standing delegation policy | yes | no | no | no | `internal/services/delegation_service.go:41-42` |
| Online store settings, publishing and Store Studio | yes | yes | no | no | `api/handlers/merchant_publishing.go:22`, `store_studio.go:107`, `store_studio_hero.go:40` |
| Custom domain settings | yes | yes | no | no | `api/handlers/domain_settings.go:174`. Adding a domain also needs the Intelligent or Specialist tier; Free gets none (`customDomainAllowed`, `domain_settings.go:90`; on `main` since #1071, `domain.CustomDomainAllowed` in `internal/domain/entitlement.go`) |
| Purchasing, stock counts, pricing check, invoice management | yes | yes | no | no | `purchasing.go:85`, `stock_count.go:42`, `pricing_check.go:53`, `invoices.go:540`; purchase orders also check the role in `internal/repository/purchase_orders.go:177` |
| Work on any task | yes | yes | only tasks assigned to their own staff record | only their own tasks | `TaskService.MayWork`, `internal/services/task_edit.go:36-47` |
| Park and record sales, confirm an Aum sale draft | yes | yes | yes | no | `api/handlers/parked_sales.go:41`, `assistant.go:184`; `internal/services/assistant_drafts.go:289` |
| Read someone else's sale draft | yes | yes | only their own | no | `assistant_drafts.go:527` |
| Use Ask Aum and Aum sessions | if the plan includes Aum | if the plan includes Aum | if the plan includes Aum | no | `api/handlers/assistant.go:64`, `aum_sessions.go:122`; `Account.AllowsAum`, `account.go:70` |
| My Day, own clock-in, checklist ticks, own tasks and comments | yes | yes | yes | yes | PIN sessions are limited to the routes in `api/handlers/store_session.go:28-38`; everything else is refused |

A block on saving applies to every role: `RequireWritable` redirects writes when the workspace subscription is read-only (`api/handlers/session.go:127`), but the current code never reaches that state (`internal/domain/subscription.go`, `Access`).

## Platform admin

A signed-in user whose email is in `ADMIN_EMAILS` can open the platform pages. Each check is by email, and anyone else gets a 404:

- `/admin` overview and CSV exports: `api/handlers/admin.go:50`.
- In-person order activation under `/admin/billing`: `api/handlers/billing.go:427`.
- The feedback inbox at `/admin/feedback`: `api/handlers/feedback.go:40`.

## How Aum authorizes

Every Aum tool run goes through `Executor.dispatch` (`internal/aum/executor.go:314-340`), which reads the person's role from the database each time, never from the session or the model:

1. **Membership.** A member's role comes from `workspace_members`. A non-member needs a live, unexpired owner grant that names the tool.
2. **Role.** A member's role must pass the tool's `Authorize` function. A specialist may run only tools marked `Specialists: true`.
3. **Plan.** The business's plan must include Aum now; with no plan check configured the run is refused (`executor.go:343-350`).

| Tool | Tier | Owner | Admin | Member | Specialist with grant | Defined in |
|---|---|---|---|---|---|---|
| `recall_business_context` | read | yes | yes | yes | no | `internal/aum/context_tools.go:63,120` |
| `propose_memory` | draft | yes | yes | yes | no | `context_tools.go:145` |
| `record_sale` | draft | yes | yes | yes | yes | `internal/aum/sale_tools.go:68-76` |
| `sale_draft_status` | read | yes | yes | yes | yes | `sale_tools.go:125` |
| `reorder_list` | read | yes, with costs | yes, with costs | yes, without costs | no | `internal/aum/stock_tools.go:79,98` |
| `expense_review` | read | yes | yes | no | no | `internal/aum/expense_tools.go:85-92` |

Other Aum rules:

- A specialist grant names 1 to 32 tools, lasts at most 30 days (`MaxGrant`, `internal/aum/grants.go:19`), cannot be given to the owner who grants it, and can only name tools that accept specialists (`grants.go:55-69`).
- A specialist sees only their own requests; a member sees their own; an owner or admin sees any in the workspace (`executor.go:296-305`).
- `ActionPolicy.Authorize` (`internal/assistant/delegation.go:37`) decides whether Aum may act without asking. High-authority kinds always go to the owner for approval. Otherwise the owner's standing policy must cover the action. Aum cannot create or widen that policy: only an owner account can (`delegation_service.go:41-42`).

## Not established from the repository

- Which email addresses are platform admins in production, and which businesses have specialist grants. That is production data.
- The full list of every handler check. This page covers the methods on `Account`, the role constants and the role checks found by searching `internal/`, `api/` and `cmd/` for them on 18 Dec 2026; a handler that authorizes some other way would be missed. The tenant matrix test (`TestRoleMatrix`, `cmd/myapp/role_matrix_test.go`) is the executable record.
