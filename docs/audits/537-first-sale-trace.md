# Audit #537: sign-up to first receipt

Trace of the current build (main at 5c80c43). All records are synthetic; tests run against CI's disposable Postgres with no seeded business data.

## Acceptance criteria

| # | Criterion | Status | Evidence |
|---|---|---|---|
| 1a | Authentication, business selection | Supported | `TestNewOwnerFirstCashSale` (emailed link, one session, replay rejected, one business per owner). Setup sent twice keeps one business: `TestNewWorkspaceHasNoSeededData`. |
| 1b | Time zone, tax | Supported | Zone asked at setup (#830): `TestOnboardingSavesTheBusinessTimeZone`. Optional tax rate at setup (#727) and on New sale: `TestNewOwnerFirstCashSale`. |
| 1c | Currency | By design, owner to confirm | No currency setting. Every amount is US dollars (`render.USD`, `formatUSD` in `api/templates.go`). Not a defect for the US launch scope; any other currency is a missing capability. Tracked in #834. |
| 1d | Redundant fields | Recorded | Setup asks for name, business name and state (required: names only). Business type, team size, state, tax rate and time zone are optional and each has a "skip" path. No field was found that asks for something the product already knows. |
| 2 | Tracked product with opening stock and price, right register, not publicly listed | Supported | `TestFirstSaleJourneyInBrowser`, `TestSignupToFirstReceiptInBrowser` (asserts `online_published` is 0). |
| 3a | Sale, receipt, remaining stock, first-sale note, dashboard | Supported | `TestNewOwnerFirstCashSale`: receipt, stock 5 to 4, first-sale note once, dashboard figures. |
| 3b | Demo data never enters live totals | Supported | `/demo` is a public client-side page and `POST /demo` is 404 (`TestPublicSaleDemo`). `TestNewWorkspaceHasNoSeededData` scans every table with a `workspace_id` column after setup and fails on any row other than the owner membership, trial, entitlement, session and audit or conversion events; the empty report and dashboard show $0.00. |
| 4 | Repeatable regression check | Supported | The three journey tests, `TestFirstSaleAccessibility` and `TestNewWorkspaceHasNoSeededData` run in CI. |

## Interruptions

After workspace creation and after the product save, a fresh browser with the same session resumes on a phone and then a desktop, and the journey ends with one business, one product and one sale: `TestSignupToFirstReceiptInBrowser`. Keyboard-only: `TestFirstSaleJourneyInBrowser`.

## Needs a person

Real email delivery time on staging, and a screen-reader pass on devices (#412).
