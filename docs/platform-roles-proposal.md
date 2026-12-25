# Platform roles: proposed permission matrix (#1126)

**Status: proposal for founder review.** Nothing here is built. It is slice 0 of Founder Executive Order Operation Aum Developer (#1126): the permission matrix the order asks for, read against the code on 18 Dec 2026, and the slices that would build it. Until the founder accepts it on #1126, [roles.md](roles.md) remains the record of what the code enforces.

Addresses are not written here. "Founder address" means the address the founder named on #1126.

## Where the code is today

| Fact | Source |
|---|---|
| A platform admin is any address in the `ADMIN_EMAILS` Fly secret. Every listed address has the same powers; there is no "supreme" level | [roles.md](roles.md), Platform admin |
| The list is read from the environment at start-up. No table records it, so granting or removing an admin leaves no record in the app and needs Fly access | `cmd/myapp/main.go` (`newBillingService`), `internal/services/billing_service.go` |
| Each staff handler re-checks the address and answers 404 to anyone else | `admin.go`, `admin_prospects.go`, `billing.go`, `feedback.go`, `pricing_notice.go` |
| An admin with no business reaches the staff pages after train 14 (#1114) | `RequireWorkspaceOrPlatformAdmin`, `api/handlers/session.go` |
| An admin with no business can turn on two-factor sign-in only after PR #1142 (#1118). No staff action asks for a fresh code (no step-up) | `api/handlers/two_factor.go` |
| Staff reach a claimed store only through owner-granted, scoped, expiring support access, and what they do there is listed to the owner | `api/handlers/support_access.go`, `internal/repository/support_delegation.go` (#870) |
| Business data changes are attributed by the audit trigger; staff page actions on unclaimed prospects and the admin list itself are not | `internal/repository/audit.go` |
| There is no staff developer or public developer role, no sandbox tenant and no developer sign-up | Searched `internal/`, `api/`, `cmd/` for the terms |

## Proposed roles

Platform roles stay separate from business roles (owner, admin, member, store PIN) and from GitHub permissions. A person can hold a platform role and own a business; neither grants the other.

| Role | Who | How it is granted |
|---|---|---|
| **Supreme administrator** | Exactly one account: the founder address | Bootstrapped once from a new `SUPREME_ADMIN_EMAIL` secret (Fly access, as today). It cannot be granted or removed from any page |
| **Platform admin** | Today's `ADMIN_EMAILS` holders during the transition | Unchanged, from the secret, until slice 3 moves them into the table; then granted and revoked only by the supreme administrator |
| **Staff developer** | People the founder trusts to build or support customer stores | Invited and revoked by the supreme administrator; access limited to the prospects or stores assigned to them |
| **Public developer** | Anyone who signs up for developer access | Self-registration with a verified email; lands in an isolated sandbox only |

## Permission matrix

"Yes" means allowed after the checks in the last column. Every check is made on the server on each request, from the database, never from the session or the page.

| Capability | Supreme admin | Platform admin | Staff developer | Public developer | Required checks |
|---|---|---|---|---|---|
| Grant or revoke platform roles | yes | no | no | no | Two-factor on; fresh code (step-up) within 5 minutes; audit row; cannot change own role |
| See the platform overview, growth counts, feedback inbox | yes | yes | no | no | Two-factor on |
| Create a private unclaimed prospect store | yes | yes | yes, assigned to self | no | Audit row |
| Edit or preview an unclaimed prospect | yes | yes | only prospects assigned to them | no | Audit row |
| Send an owner the single-use claim link | yes | yes | no | no | Step-up; founder authorization for any outreach stays in force (Order 029) |
| Open a claimed business's pages | only under that owner's support access grant | same | same, if the owner named them | no | Owner consent, scope and expiry as in #870 |
| Activate an in-person plan order | yes | yes | no | no | Step-up; financial rules unchanged |
| Pricing notice, commercial activation, Stripe | no change: founder-only by order, not by role | no | no | no | Order 029 founder reservations |
| Delete or remove any business data | no page grants this | no | no | no | `docs/clean-slate.md` only |
| Impersonate another user | no one | no | no | no | Not built, by design |
| Create sandbox stores with synthetic data | yes | yes | yes | yes, own sandbox only | Sandbox flag on the business; abuse limits per account and per day |
| See real merchant data, platform settings, billing, secrets | per rows above | per rows above | assigned prospects only | never | Tenant isolation tests |

**Invariants**

1. Exactly one supreme administrator. Changing it needs Fly access and the four-step order in [roles.md](roles.md) (add, verify, then remove).
2. No account can raise its own role, and no role grants a higher one.
3. Revoking a role signs out that account's sessions at once.
4. The supreme role does not bypass owner consent, two-factor, step-up, tenant isolation or financial controls.
5. Every role change and every staff action on a prospect writes an append-only audit row: who, what, when, and the target.
6. A sandbox business can never be claimed by a real owner, published, billed, or mixed into platform counts.

## Slices

Each is one small PR with negative authorization tests, independently reviewed, merged under the LOCK.

| # | Slice | Depends on | Notes |
|---|---|---|---|
| 0 | This proposal | — | Docs only |
| 1 | Admin two-factor | train 14 | PR #1142 (#1118), Claude Pro |
| 2 | Founder admin sign-in accepted on production | train 14 deployed; founder sets `ADMIN_EMAILS` | #889 founder steps; needs a signed-in person |
| 3 | `platform_roles` table and append-only audit; supreme admin bootstrap; read-only role list page | 0 accepted | Migration; existing `ADMIN_EMAILS` still honoured |
| 4 | Step-up: fresh code required for role changes, claim links and order activation | 1, 3 | |
| 5 | Grant and revoke UI with session invalidation and no self-escalation | 3, 4 | |
| 6 | Staff developer role with prospect assignment | 5 | |
| 7 | Sandbox tenant flag and public developer self-registration with abuse limits | 3 | Needs founder decision below |
| 8 | Retire `ADMIN_EMAILS` as a source of authority | 5 in production and verified | Keep it only for alerts, or replace with `ALERT_EMAILS` |

## For the founder to decide

1. Accept, change or reject the matrix above.
2. Public developer sign-up (slice 7): open now, invitation-only first, or later.
3. Whether platform admin remains a separate level after slice 8, or only supreme admin and staff developer remain.
4. Step-up window: 5 minutes is proposed.
