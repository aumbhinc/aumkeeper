# Tenant isolation release audit

Tracking: #140. Status: initial route inventory only; not a security signoff.

## Verified route wiring in main
- Dashboard, products, customers, orders, invoices, staff, timeclock, tasks, task media, payroll, ledger, executive, team and merchant storefront settings use RequireWorkspace and RequireWritable via protect (staff edit wiring requires separate review).
- Billing, admin overview/export, admin billing and feedback use RequireWorkspace; verify handler-level role and platform-admin checks separately.
- Auth, onboarding, invite, public shop/cart/checkout and Stripe webhook have distinct trust boundaries. Verify each independently; public checkout is GET-only at this baseline.

## Required regression matrix
| Boundary | Required negative test |
|---|---|
| Tenant A vs B | A cannot read, edit, delete or export B records using guessed IDs |
| Staff roles | Staff cannot manage billing, roles, sensitive costs or payroll without permission |
| Public commerce | Disabled storefronts and unpublished products cannot be accessed; cart cannot cross tenants |
| Sessions and invites | Expired/replayed tokens and unauthorized workspace switching fail closed |
| Platform admin | Ordinary tenant owners cannot access platform administration or CSV exports |
| Billing webhook | Invalid signatures and replayed events cannot alter entitlements |
| PDFs and media | Direct IDs cannot bypass workspace and role checks |
| Mutations | Cross-origin requests and read-only accounts cannot mutate protected data |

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
| `/data` | 200 | 200 | 200 | → My day | — |
| `/data/export.zip` | 200 | 200 | 403 | → My day | own data only (`TestExportAndDeleteBusiness`) |
| `/data/audit` | 200 | 403 | 403 | → My day | — |
| `/executive` | 200 | 200 | **403** (was 200) | → My day | own figures only |
| `/executive/export.csv` | 200 | 200 | 403 | → My day | — |
| `/products/catalog.pdf` (no costs) | 200 | 200 | 200 | → My day | — |
| `/team`, `/billing`, `/invoices` | 200 | 200 | 200 | → My day | own records only |
| `/invoices/{id}.pdf`, `/orders/{id}/receipt` | 200 | 200 | 200 | → My day | 404 |
| `/customers/{id}/statement` | 200 | 200 | 403 | → My day | 404 |
| `/customers/{id}`, `/products/{id}` | 200 | 200 | 200 | → My day | 404 |
| `/admin`, `/admin/users`, `/admin/growth`, `/admin/businesses.csv`, `/admin/billing`, `/admin/feedback` | 404 | 404 | 404 | → My day | 404 (Staff: 200) |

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

After the trial ends (`trial_ends_at` in the past, `domain.EarlyAccess` off as in tests): every read and download above gives the same answer as during the trial, for every role. Owner and admin saves (ledger add and delete, team invite, add customer, invoice payment add and remove, void, cash drawer, payroll) go to `/dashboard?plan=ended` and change nothing. Billing stays reachable so the owner can subscribe, and the owner can still delete the business. Note: while `domain.EarlyAccess` is on in production, no trial ends, so the read-only state is reached only by a canceled plan.

Gap found and fixed with this test: members could open `/executive`, which shows sales, gross profit (from costs), collections and outstanding invoices, none of which members see elsewhere. It is now owners and admins only, like the ledger, and the Reports menu item is hidden for members.

Still open (see #547): members can void unpaid invoices and remove recorded invoice payments, which is a money reversal that owners and admins alone may do for sales. `/data/time-zone` accepts a change from the owner after the trial ends (it isn't behind `RequireWritable`).
