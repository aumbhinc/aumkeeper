# The owner's recommendations and brief

| | |
|---|---|
| **Purpose** | What `/advice` and `/brief` say, from which records, and what they never do (#1467, #1468, #1469, #1470). |
| **Status** | Current when the code beside it is on `main`. |
| **Sources** | `internal/advice` (rules, no database), `internal/repository/advice_repo.go` (reads), `api/handlers/advice.go`. |

## What holds everywhere

- Owner only, checked in the handler and again in the database snapshot.
- Read only. No price, order, message or task is made or changed.
- No AI model is called. Every figure is arithmetic on recorded data.
- A missing cost is unknown, never zero. Too few records give no recommendation.
- An estimate says how it was worked out and what could make it wrong.

## Periods

The recent period is the last 28 whole days in the business's time zone, ending yesterday; the earlier one is the 28 before. Both hold the same weekdays. The brief for today is set against the same weekday in the last four weeks, each cut off at the same time of day. Orders not handed over yet count in every brief, in the period and in what it is set against, and the page says how much they are. The recommendations about the whole business use sales handed over. A week or four weeks are compared only when the business was already selling when the earlier period began.

## Recommendations

| Kind | Speaks when |
|---|---|
| `sold-below-cost` | what customers paid, after discounts, was less than the captured cost |
| `priced-below-cost` | the price on file is at or under the cost, with stock to sell |
| `thin-margin` | the product keeps less than half of what the store keeps overall (store: 20+ sales, every cost known) |
| `missing-cost` | it sold for $20 or more and has no cost on file |
| `cost-rose` | the last delivery cost 5% more than the one before, from the same or an unnamed supplier |
| `sales-fell` | units fell 40% or more against the four weeks before, and it is in stock |
| `many-returns` | 3 or more units and 10% or more came back |
| `sold-out` | none left, and it sells |
| `reorder` | stock and orders won't last through delivery and a week |
| `too-much-stock` | 120 or more days of sales on hand |
| `not-selling` | no sale or delivery in 60 days |
| `over-ordered` | what is on order would make 120 or more days |
| `cheaper-supplier` | another supplier's recorded price in the last 180 days was 5% lower |
| `counted-short` | shelf counts found less than the records |
| `margin-fell` | the store's margin fell by 2 points or more |
| `discounts-grew` | discounts rose by 2 points, to 3% of sales or more |
| `break-even` | last month's gross profit didn't cover the expenses posted in the books |
| `expense-rose` | an expense account was 20% and $50 over its average for the months, of the three before, that had a bill (at least two) |
| `quiet-hour` | an hour earned under a third of the usual gross profit for an hour of staff time |
| `waste` | recorded waste of a product cost $20 or more |
| `overdue` | a customer has invoices past due |
| `late-order` | a purchase order is past its expected date |

Order quantity: sales a day × (delivery days + 14), less stock and orders already sent. A draft or approved order that hasn't been sent isn't subtracted, because the supplier hasn't seen it; the page says what to do with it. Delivery days are the last supplier's; without one, 7 is assumed and the page says so.

**Goods only.** `sold-out`, `reorder`, `too-much-stock`, `not-selling`, `over-ordered` and `counted-short` need a stock number that means things on a shelf. A product counts as goods when a delivery with a cost was ever recorded for it. In a retail or wholesale business it also counts with any delivery, or with stock under 1,000. Products sold by quote never do. When made-to-order dishes land (#1161), exclude them here by their own flag.

**Not counted yet.** A product nobody has counted (stock 0, no stock movement, no posted count of 0) shows a blank, not an empty shelf. It gets none of the six kinds above, and `/advice` says once how many there are, with a link to Count stock.

**Per unit** figures come from the sales alone. A damaged return gives the money back but not the goods, so after returns neither the price nor the cost is a unit's. A voided sale counts as neither a sale nor a return, and units refunded with the goods back on the shelf are taken off the line before price and cost are worked out. The pace takes off only the returns of the period's own sales. Units on open orders are part of the pace, because they have left the stock count.

**Break-even** needs 5 days with sales in the four weeks before the month and 10 in it. Income tax is left out.

The thresholds are judgement calls, kept together at the top of `internal/advice/rules.go`. The amounts are in the business's own currency and aren't scaled for it: $20 and 20 rupees use the same number.

## Not here yet

Postponing a recommendation and measuring what happened after an approval (#1472) need a migration.
