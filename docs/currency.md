# Currency (#1333, #1332)

Founder decision, 22 Dec 2026 (Operation Aum Global, #1332): AumKeeper works in each business's own currency, starting with US dollars and Nepalese rupees. This replaces the USD-only decision of 16 Dec 2026 (#834).

**State now:** the foundation only. Every business is `US` / `USD`, and owners cannot choose anything else yet. Nepal is registered but not offered until #1341.

## Rules

- **One business, one currency.** `workspaces.country` and `workspaces.currency` hold ISO codes.
- **No conversion.** AumKeeper stores no exchange rate and never converts an amount.
- **The currency is fixed once amounts exist.** A database trigger refuses to change it after the business has a product, order, invoice, ledger entry, purchase, payroll run or any other priced record (`workspace_has_amounts`). A migration that adds a table holding a business's amounts adds that table to the function.
- **Amounts are stored in hundredths** in every currency: `NUMERIC(…,2)` or whole cents.
- **One place prints currency:** `internal/currency`. New code calls `currency.For(ws.Currency).Format(v)` or `.Cents(c)`, and never writes a `$` itself. `render.USD` remains for amounts that are always US dollars and for pages not converted yet (#1334, #1335).
- **AumKeeper's own prices are always US dollars** (#1343), whatever currency the business uses. Plan prices, plan orders, invoices and receipts, pricing notices and AI spending are written with `currency.PlatformFor(ws.Currency)`: `$` for a US dollar business and `US$` otherwise. Public pages have no business and show `$`.

## Adding a currency

1. Add it to `currencies` in `internal/currency/currency.go`: code, name, symbol, decimals and grouping. A currency with three decimals needs wider columns first.
2. Add its country to `countries`, with `Offered` false.
3. Check its tax, payroll and address rules, then set `Offered`.
