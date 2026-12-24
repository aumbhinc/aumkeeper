# Currency (#1333, #1332)

Founder decision, 22 Dec 2026 (Operation Aum Global, #1332): AumKeeper works in each business's own currency, starting with US dollars and Nepalese rupees. This replaces the USD-only decision of 16 Dec 2026 (#834).

**State now:** the foundation only. Every business is `US` / `USD`, and owners cannot choose anything else yet. Nepal is registered but not offered until #1341.

## Rules

- **One business, one currency.** `workspaces.country` and `workspaces.currency` hold ISO codes.
- **No conversion.** AumKeeper stores no exchange rate and never converts an amount.
- **The currency is fixed once amounts exist.** A database trigger refuses to change it after the business has a product, order, invoice, ledger entry, purchase, payroll run or any other priced record (`workspace_has_amounts`). A migration that adds a table holding a business's amounts adds that table to the function.
- **Records keep their currency (#1338).** Orders, invoices, payments, ledger entries, journals, purchase orders, bills and payroll runs have a `currency`. The database copies it from the business when the row is inserted, refuses a different one, and never lets it change. Code doesn't set it. A new table of financial records gets the same two triggers.
- **Totals across businesses are per currency.** No report adds up money from several businesses today; staff pages only count records. One that does must group by `currency`.
- **Amounts are stored in hundredths** in every currency: `NUMERIC(…,2)` or whole cents.
- **One place prints currency:** `internal/currency`. New code calls `currency.For(ws.Currency).Format(v)` or `.Cents(c)`, and never writes a `$` itself. `render.USD` remains for amounts that are always US dollars and for pages not converted yet (#1334, #1335).
- **AumKeeper's own prices are always US dollars** (#1343), whatever currency the business uses.

## Adding a currency

1. Add it to `currencies` in `internal/currency/currency.go`: code, name, symbol, decimals and grouping. A currency with three decimals needs wider columns first.
2. Add its country to `countries`, with `Offered` false.
3. Check its tax, payroll and address rules, then set `Offered`.
