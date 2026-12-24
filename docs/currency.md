# Currency (#1333, #1332)

Founder decision, 22 Dec 2026 (Operation Aum Global, #1332): AumKeeper works in each business's own currency, starting with US dollars and Nepalese rupees. This replaces the USD-only decision of 16 Dec 2026 (#834).

**State now:** the foundation only. Every business is `US` / `USD`, and owners cannot choose anything else yet. Nepal is registered but not offered until #1341.

## Rules

- **One business, one currency.** `workspaces.country` and `workspaces.currency` hold ISO codes.
- **No conversion.** AumKeeper stores no exchange rate and never converts an amount.
- **The currency is fixed once amounts exist.** A database trigger refuses to change it after the business has a product, order, invoice, ledger entry, purchase, payroll run or any other priced record (`workspace_has_amounts`). A migration that adds a table holding a business's amounts adds that table to the function.
- **Amounts are stored in hundredths** in every currency: `NUMERIC(…,2)` or whole cents.
- **One place prints currency:** `internal/currency`. New code calls `currency.For(ws.Currency).Format(v)` or `.Cents(c)`, and never writes a `$` itself. Store pages, order messages and stock notes call `.Plain(c)`: they always wrote US dollars without separators, and US text does not change. `render.USD` remains for amounts that are always US dollars and for pages not converted yet (#1334, #1336, #1343).
- **AumKeeper's own prices are always US dollars** (#1343), whatever currency the business uses.

## Aum (#1342)

- **Every model request about a business says its country and currency** (`assistant.Business.Prompt`), and prompts name that currency where they ask for an amount. Outside the United States they also ask for no foreign prices, taxes, laws or benchmarks. The website helper has no business and is unchanged.
- **The currency comes from the workspace:** the session for a command, and the database again before any tool runs (`Executor.dispatch`).
- **Tool results carry a currency code.** The command bar writes amounts from `<html data-currency…>` (#1334), and in a photographed invoice's lines it refuses a cost typed with another currency's symbol.
- **Another currency stops and asks.** The model reports the currency a command, invoice or price tag shows. `Business.foreignCurrency` checks that, and any symbol left on a photographed amount, in Go: anything other than the business's own gives a question and no draft or price. A document that shows no currency counts as the business's.
- **A sign means the business's currency only if that currency uses it.** `Signs` in `internal/currency` says which do: in an NPR business `Rs` means NPR and `$` never does; in a USD business the reverse. The prompts are written from it (`Business.currencyRule`).
- **The owner's own words are checked too.** For a sale or an invoice, `Currency.ForeignIn` looks in the typed command and the pasted invoice for another currency's sign, code or name next to a number (`$50`, `50 USD`, `C$20`, `€5`), whatever the model reported. Names and SKUs from the catalog are skipped. `RS 232` and `RS232` are read as model names unless the words around them show a price.
- **A price tag in another currency leaves the price blank and asks**, on the product form and when going online.
- **What AumKeeper pays for AI stays in US dollars** (#1343).

## Adding a currency

1. Add it to `currencies` in `internal/currency/currency.go`: code, name, symbol, signs, decimals and grouping. A currency with three decimals needs wider columns first.
2. Add its country to `countries`, with `Offered` false.
3. Check its tax, payroll and address rules, then set `Offered`.
