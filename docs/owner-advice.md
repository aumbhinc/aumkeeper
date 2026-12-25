# The owner's recommendations and brief

| | |
|---|---|
| **Purpose** | What `/advice` and `/brief` say, from which records, and what they never do (#1467, #1468, #1469, #1470). |
| **Status** | Current when the code beside it is on `main`. |
| **Sources** | `internal/advice` (rules, no database), `internal/repository/advice_repo.go` (reads), `api/handlers/advice.go`. |

## What holds everywhere

- Owner only, checked in the handler and again in the database snapshot.
- No price, order, message or task is made or changed. Only an owner's answer is stored.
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

The thresholds are judgement calls, kept together at the top of `internal/advice/rules.go`. `advice.Scale` makes them fit the currency: $20 and Rs 2,000. It is a judgement about small amounts, not an exchange rate, and nothing is converted with it.

## When the records are thin

The page names what is missing, how far along it is and what it would show (`internal/advice/gaps.go`), and asks only for what this kind of business has. It makes no finding from thin records.

## Checking the forecasts

Every quantity rests on the pace of sales. The page checks that pace against what then happened: what it would have expected four weeks ago, using only sales typed by then, and what was sold since. A product that ran out in between is left out and counted. Fewer than five products gives no figure. When fewer than half were close, the page says to treat quantities as a starting point.

`TestAdviceScenarios` runs healthy, troubled and brand-new retail, restaurant and service businesses in USD and NPR, and lists exactly what must be said about each.

## Answers and outcomes

An owner can answer *I'll do this*, *Ask me in 7 days* or *No thanks* (`advice_decisions`). An answer is recorded and changes nothing else. The recommendation is worked out again from the records before the answer is saved.

- It comes back after 29 days (approved), 7 (postponed) or 28 (turned down), or sooner when it becomes more urgent, or its estimate grows by half and by a small amount ($20, Rs 2,000). A month's break-even or bill is its own question.
- The form says what the page showed. If the matter has become more urgent or much larger since, the answer isn't recorded and the page shows the latest.
- After an approval the page shows the product's gross profit in the four weeks before and after, both read from the records as they are now; or the money in its stock, or what the customer owes past due, then and now. It shows no result before four weeks have passed, for a product that had been on file for less than four weeks, or with a cost missing, and says why. Kinds with no one figure to compare say so.
- An answered shortage is asked about again if goods have arrived since. Kinds without an estimate (returns, late orders, missing costs, a price below cost) come back early when their count grows by half and at least 3.
- At most three customers and three wasted products are listed at once. The next ones follow as these are answered.
- It never says that the decision caused the change.

## Is it worth anything?

`/admin/advice` (AumKeeper staff only) counts, over 90 days, how each kind was answered, how gross profit moved after an approval, how close the forecasts were, and owner time saved. A figure appears only with five businesses, or five timed people, behind it. Estimates are never added up as results. Recommendations and the brief use no AI model; the page shows what the rest of AumKeeper spends on AI.

Time saved comes from the consented task timing ([task-timing.md](task-timing.md)): four tasks, each done the usual way and with the new pages. Nothing is claimed before people have done it.
