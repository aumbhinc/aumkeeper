# Commercial activation: ending early access

| | |
|---|---|
| **Purpose** | What has to be true before a business can pay AumKeeper, what the early-access switch changes, and how to flip and undo it |
| **Owner** | Founder decides. Engineering prepares, merges on the founder's word and verifies |
| **Status** | Conditionally authorized by Founder Executive Order 021 (18 Dec 2026). Not activated: early access is on, and the switch waits for the conditions below |
| **Last verified** | 19 Dec 2026, against `main` at `944614c` (Operation First Dollar audit, #776). Production was not read |
| **Sources** | The code paths cited below; issue #145 (the 9 Dec 2026 launch decision); the founder checklist #1073 |

## Where things stand

Early access is one constant in the code: `EarlyAccess = true` in `internal/domain/early_access.go`. It is the founder's launch decision of 9 Dec 2026 (#145): everything free, nothing locks, no plan sold. It is not a setting or a secret. Changing it is a one-line pull request and a deploy.

While it is on, no business can become a paying customer: `POST /billing/order` and `POST /billing/checkout` are refused (`api/handlers/billing.go:103`). Mission 100 cannot start until it is off.

## Order 021: the conditions for the switch

Founder Executive Order 021 ("Operation Aum Revenue", 18 Dec 2026) authorizes the switch (#1082) once these hold. The switch is merged only when conditions 1 to 8 are evidenced on #776. Condition 9 gates the words "generally commercially ready", not the switch.

| # | Condition | What counts as evidence | State on 18 Dec 2026 |
|---|---|---|---|
| 1 | The promised pricing notice is implemented, verified, and sent to existing legitimate business owners | The notice is in the product with CI tests; a test send is seen delivered; a platform admin sends it to each legitimate business from the admin page | Built (`/admin/pricing-notice`, #1092; pricing starts 14 days after the send, `domain.PricingStartsOn`). Not sent |
| 2 | Picayune G Mart and all legitimate customer data are preserved. No business is deleted to avoid notifying it | Nothing is removed; [clean-slate.md](clean-slate.md) says so | Holds. Nothing has been removed |
| 3 | The read-only activation preview is run | Its three rows of counts are recorded on #776 | Not run |
| 4 | `SALES_EMAIL` and `ADMIN_EMAILS` are configured and notification mail is delivered | The admin page shows both as set; a test message to the sales address shows as delivered in the mail provider's log | Not verified |
| 5 | A documented notification period passes before activation | The period below; the switch is merged no earlier than the latest "pricing starts" date among the notices sent | Period set. Clock not started |
| 6 | The complete Intelligent journey is verified: order, invoice, in-person payment, receipt, plan activation | One CI test walks all of it through the real handlers; after the switch, one real run on production | CI part met: `TestIntelligentSubscriptionJourney` (`cmd/myapp/intelligent_journey_test.go`). The production run waits for the switch |
| 7 | Free is $0 and Intelligent is $69 a month. Specialist is $690 a week per location and cannot be ordered until separately authorized | The plan definitions and `SpecialistComingSoon` (`internal/domain/subscription.go:153,163,237`); #979 stays unmerged | Holds |
| 8 | Stripe stays disabled. No automatic charges | The Stripe secrets are unset in production; the admin page shows card checkout off | Holds in the code when the secrets are unset. The production setting has not been seen |
| 9 | General commercial readiness is declared only after the readiness items on #1073 | #1073 | Open: restore drill, `SMOKE_SESSION`, branch protection |
| 10 | Fable is the merge executor under the established governance | [AGENTS.md](../AGENTS.md), "Merge authority" | Holds |

## Notification period

Fourteen days. A business's pricing starts no earlier than 14 days after the day its notice is sent, and early access ends no earlier than the latest of those dates. Set on 18 Dec 2026 under Order 021, condition 5, as a standard default. The founder may lengthen it before the first notice goes out; after that, a longer period needs a second notice.

## What changes the moment it is off

| | Early access on (today) | Early access off |
|---|---|---|
| What a business may use | Everything, as Intelligent (`internal/domain/entitlement.go:155`) | Its paid plan; otherwise its complimentary first month while that lasts; otherwise Free (`Entitle`, same file) |
| A business on Free | n/a | Keeps all manual work and its data. Nothing locks and nothing is charged (`Access`, `internal/domain/subscription.go`). It loses Aum, automation and remote professional support from Aum Influencers (`entitlement.go:30-33`) |
| Ordering a plan | Refused | Owners and admins place an order to pay in person: `POST /billing/order` |
| Paying by card | Off | Still off while the Stripe secrets are unset (`cmd/myapp/main.go:1243`). Turning Stripe on is a separate founder decision |
| Specialist | Hidden as "Coming soon" | Still "Coming soon" until `SpecialistComingSoon` is turned off (draft #979) |
| Trial emails | Do not run (`cmd/myapp/main.go:217`) | Run every hour: one reminder to a business whose 30-day sign-up trial ends within 3 days, one follow-up to a business whose trial ended in the last 7 days. Sent once each, to the person who created the business (`internal/repository/trial_email_repo.go`, `internal/lifecycle/trial.go:28-29`). They offer a card only when card checkout is set up, otherwise paying in person only (#1151) |
| Public wording | "Free during early access" | The plans and prices, on the home page, feature pages, help, billing and the website helper (`api/templates/home.html`, `internal/render/help.go`, `api/handlers/public_assistant.go`, `internal/domain/plan_copy.go`) |

Prices are in the plan table in [production-configuration.md](production-configuration.md).

## How a business becomes a paying customer

Payment is taken in person and recorded by hand. No card is charged by the system.

1. An owner or admin opens Billing, chooses Intelligent and places an order (`POST /billing/order`).
2. The address in `SALES_EMAIL` gets an email for the order (`internal/services/billing_service.go:39`). If that variable is unset in production, nobody is told.
3. Payment is taken outside AumKeeper.
4. A platform admin (an address in `ADMIN_EMAILS`) activates the order for the periods paid: `POST /admin/billing/orders/{id}/activate` (`api/handlers/billing.go:413-463`). The plan turns on and its paid-through day is set.
5. A later period is another order and another activation. An in-person plan keeps working for 14 days past its last paid day (`InPersonGrace`).

## Before the switch

These are the founder's, and they are on #1073.

1. **Keep the promise the site makes.** Four surfaces say "We'll email you before any pricing starts": the home page (`api/templates/home.html:115,157`), the billing page (`api/templates/billing.html:35`), help (`internal/render/help.go:66`) and the website helper (`api/handlers/public_assistant.go:118`). The email goes to every legitimate business first (Order 021, condition 1). Removing a business is not a way around it (condition 2): Picayune G Mart is a legitimate business and its data is preserved.
2. **Look before flipping.** Run `db/maintenance/activation_preview.sql`. It is read-only and prints three rows of counts: where every business lands (paid, complimentary month, Free), how many trial emails would start going out, and how many orders are waiting. It needs database access, as in [database-recovery.md](database-recovery.md).
3. **Make sure an order reaches a person.** Confirm `SALES_EMAIL` and `ADMIN_EMAILS` are set in production ([environment-variables.md](environment-variables.md)), and that a test message to the sales address is delivered.
4. **Specialist stays hidden** (Order 021, condition 7). #979 is not part of this switch.

## The switch

When conditions 1 to 8 are evidenced on #776, merge the draft pull request #1082 ("End early access"). It is one line and is already green in CI. The merge deploys through the normal release path: lock on #776, deploy, smoke check, automatic rollback if the check fails ([deploy-smoke.md](deploy-smoke.md)).

## After the switch

The deploy smoke check does not sign in, so these need a person or the `SMOKE_SESSION` secret:

1. Signed in as an owner of a development store, open Billing: the plans and an order button are shown, not "Free during early access".
2. Place one order for Intelligent. Confirm the `SALES_EMAIL` mailbox got it.
3. Signed in as a platform admin, activate that order for one month. Confirm the store's Billing page shows the plan as paid with the right paid-through day.
4. In a store on Free, send Ask Aum a message: it is refused with a message that the feature needs a plan (`RequireFeature`, `api/handlers/entitlement.go:23`), and nothing is sent to the model.

## To undo

Set `EarlyAccess` back to `true` and merge. Every business is back on "everything on". Orders and activations already recorded are kept. Trial emails already sent cannot be recalled.

## What is not ready, and does not block the switch

- **Partial payments and refunds for plan orders** (#1014): written and green, held until the database restore rehearsal passes (#46). Until then an order is activated only when paid in full.
- **Card payments**: Stripe is off by founder order.
- **The path has never run on production.** CI covers it on every run: the test suites of `internal/domain`, `internal/render`, `api/handlers` and `cmd/myapp` run with early access off (`plans_on_test.go` in each).

## Commercial targets (Order 021)

| Milestone | Paying Intelligent businesses | Monthly recurring revenue |
|---|---|---|
| First paying customer | 1 | $69 |
| First five | 5 | $345 |
| First 25 | 25 | $1,725 |
| First 100 | 100 | $6,900 |

Counted as [commercial-playbook.md](commercial-playbook.md) counts it: active, paid subscriptions only. The order of work is real customers, successful onboarding and measurable gains in a business's profit, ahead of new features.
