# Commercial activation: ending early access

| | |
|---|---|
| **Purpose** | What has to be true before a business can pay AumKeeper, what the early-access switch changes, and how to flip and undo it |
| **Owner** | Founder decides. Engineering prepares, merges on the founder's word and verifies |
| **Status** | Prepared, not activated. Early access is on |
| **Last verified** | 18 Dec 2026, against `main` at `0069b6c`. Production was not read |
| **Sources** | The code paths cited below; issue #145 (the 9 Dec 2026 launch decision); the founder checklist #1073 |

## Where things stand

Early access is one constant in the code: `EarlyAccess = true` in `internal/domain/early_access.go`. It is the founder's launch decision of 9 Dec 2026 (#145): everything free, nothing locks, no plan sold. It is not a setting or a secret. Changing it is a one-line pull request and a deploy.

While it is on, no business can become a paying customer: `POST /billing/order` and `POST /billing/checkout` are refused (`api/handlers/billing.go:103`). Mission 100 cannot start until it is off.

## What changes the moment it is off

| | Early access on (today) | Early access off |
|---|---|---|
| What a business may use | Everything, as Intelligent (`internal/domain/entitlement.go:155`) | Its paid plan; otherwise its complimentary first month while that lasts; otherwise Free (`Entitle`, same file) |
| A business on Free | n/a | Keeps all manual work and its data. Nothing locks and nothing is charged (`Access`, `internal/domain/subscription.go`). It loses Aum, automation and remote specialist support (`entitlement.go:30-33`) |
| Ordering a plan | Refused | Owners and admins place an order to pay in person: `POST /billing/order` |
| Paying by card | Off | Still off while the Stripe secrets are unset (`cmd/myapp/main.go:1243`). Turning Stripe on is a separate founder decision |
| Specialist | Hidden as "Coming soon" | Still "Coming soon" until `SpecialistComingSoon` is turned off (draft #979) |
| Trial emails | Do not run (`cmd/myapp/main.go:217`) | Run every hour: one reminder to a business whose 30-day sign-up trial ends within 3 days, one follow-up to a business whose trial ended in the last 7 days. Sent once each, to the person who created the business (`internal/repository/trial_email_repo.go`, `internal/lifecycle/trial.go:28-29`) |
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

1. **Keep the promise the site makes.** Four surfaces say "We'll email you before any pricing starts": the home page (`api/templates/home.html:115,157`), the billing page (`api/templates/billing.html:35`), help (`internal/render/help.go:66`) and the website helper (`api/handlers/public_assistant.go:118`). The notice goes to every business first. Existing businesses are kept, and none is removed to avoid sending it (Founder Executive Order 021). At least one belongs to a real business taking part in a pilot (#942).
   - **The notice (#1086).** A platform admin sends it from `/admin/billing`, section "Notice before pricing starts". The section shows how many businesses are notified, still owed one or have no address, and the exact email. To send, choose the day pricing starts, at least 14 days from today (Order 021's notification period, `PricingNoticeMinDays`), and type `send pricing notice` (capital letters don't matter). It goes once to the person who created each business, the same person the trial emails go to. It never goes out on its own: no schedule, no setting.
   - **What it says.** The plans and prices from the plan catalog (`internal/domain/subscription.go`), so Specialist reads "coming later" while it is hidden; that nothing is charged unless a paid plan is chosen; that a business without a plan moves to Free on that day, or when its included month of Intelligent ends if that is later, with its manual work and data kept; that paid plans are paid in person and no card is charged automatically. Code: `internal/lifecycle/pricing_notice.go`.
   - **Evidence.** Every attempt is a row in `pricing_notices`: recipient, the date announced, who pressed send, when, and `sent` or `failed` with the mail server's error. A business gets at most one `sent` row (a unique index); a failed one is retried the next time send is pressed. If the request is cancelled part way, the attempt in flight is still recorded and nothing more is sent. `sent` means the mail server accepted it, not that it reached the inbox: inbox placement is still untested (#40).
   - **Before pressing send:** the founder decides the date, and confirms that `SMTP_HOST`, `MAIL_FROM` and `BASE_URL` are set (the page says when they are not). Pick a date that leaves time to read it; the site promises the email before pricing starts, so #1082 merges on or after that date.
2. **Look before flipping.** Run `db/maintenance/activation_preview.sql`. It is read-only and prints four rows of counts: where every business lands (paid, complimentary month, Free), how many trial emails would start going out, how many orders are waiting, and how many businesses have had the pricing notice. It needs database access, as in [database-recovery.md](database-recovery.md).
3. **Make sure an order reaches a person.** Confirm `SALES_EMAIL` and `ADMIN_EMAILS` are set in production ([environment-variables.md](environment-variables.md)).
4. **Decide Specialist** (#979) at the same time or leave it hidden.

## The switch

Merge the draft pull request #1082 ("End early access"). It is one line and is already green in CI. The merge deploys through the normal release path: lock on #776, deploy, smoke check, automatic rollback if the check fails ([deploy-smoke.md](deploy-smoke.md)).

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
