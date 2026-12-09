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
