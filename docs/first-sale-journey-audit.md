# First-sale journey audit (#537)

From a brand-new merchant with no seeded data to the first receipt, traced in
a real browser. Checked 2026-12-14 on `main` at `b49c3bc` plus this branch.

**Result: the critical path works.** A new owner can sign up, set up the
business, add a product with opening stock and sell it for cash. They can
leave and come back on another device at two points without losing their
place, and the records come out right. One gap needs a decision (sales tax,
below). Two small defects were fixed here.

## Repeatable check

`TestFirstSaleJourneyInBrowser` (`cmd/myapp/first_sale_journey_browser_test.go`)
runs the whole path on every PR, in Chrome, against Postgres:

1. On a phone (390 px): sign up on the home page, open the emailed link,
   continue, and set up the business.
2. **Interrupted after the business is created:** a fresh browser with the
   same session opens the dashboard. "Make your first sale" is still the
   next step. Add the first product with price, cost and 10 in stock.
3. **Interrupted after the product is saved:** a fresh desktop browser
   (1280 px) opens New sale and sells one unit for $20 cash.
4. Back on the dashboard.

It fails on any script error, and checks the records afterwards.

Set `JOURNEY_SHOT_DIR=<dir>` to save a screenshot of every step.

## Expected and observed

| Check | Expected | Observed |
|---|---|---|
| Sign-in | Email link only, no password | One email with a verify link; the link opens a Continue page and signs in |
| Business setup | Name, business, industry, team size, state | As expected, lands on the dashboard with "Journey Grocery is ready" |
| Currency, timezone, tax | Set up or explained | **Not asked.** Currency is USD and the timezone is server-wide. Sales tax defaults to none until the owner types a rate inside a sale. See gap 1 |
| Resume after setup | Next step still offered | "Make your first sale" card shown in a fresh browser |
| First product | Tracked, priced, with opening stock | Saved with 10 in stock; returns straight to New sale with it highlighted |
| Not listed online | Register product is not public | `online_published` false |
| Resume after product save | Product ready to sell on another device | Shown on New sale at 1280 px |
| Sale | Cash, change, receipt | "Sale complete · $12.00 paid", change $8.00, receipt ORD-0001 |
| Stock | 10 − 1 | 9 |
| Records | One business, product and sale | 1, 1 and 1; the sale is fulfilled at $12.00 |
| Dashboard after | Sale counted, first-sale card gone | Shows $12.00; no "Make your first sale" |
| Demo data | Never in live totals | No sample products or orders in the workspace |

## Time

Server and browser time on a laptop, with no human typing. The whole path
is 7 screens and takes under 5 seconds of machine time, so the time a
person takes is all reading and typing.

| Step | Seconds |
|---|---|
| Sign up with an email | 0.23 |
| Open the emailed link and continue | 0.21 |
| Set up the business | 0.14 |
| Resume: add the first product | 0.60 |
| Resume on desktop: sell it for cash | 0.31 |
| Back on the dashboard | 0.08 |
| Total, including browser start-ups | 4.93 |

## Gaps and defects

1. **Sales tax is never asked for (gap, needs an owner decision).** A US
   shop that charges sales tax rings up its first sales with no tax unless
   the owner finds the rate field inside New sale. Recommendation: ask for
   the sales tax rate during business setup (prefilled from the state, with
   "No sales tax" as an explicit choice), and show it on the first receipt.
   Belongs with onboarding in #142.
2. **Fixed here: the first-sale hint read "Then you'll go straight back to
   your first sale"** before the owner had been anywhere. It now says what
   to enter and what happens next.
3. **Fixed here: two primary buttons on a new owner's dashboard.** "Add your
   first product" competed with "Practice sales and invoice scans". Practice
   is now a secondary button until the first sale.
4. **Open: the floating Aum button covers controls on phones** (the "Clock
   in" quick action on the dashboard). Tracked separately.
5. **Not covered by this check: keyboard only and screen readers.** The
   accessibility pass for signup and the first sale is #412 (#560 merged).
