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

## Tax name, number and rate (#1339)

- **One tax per business.** The owner sets its name, the business's registration number and the rate on **Tax settings** (`/addorder/tax`, linked from the rate on New sale). `workspaces.tax_name` and `tax_number` are `''` until then; `''` for the name means the usual one in the country.
- **Country defaults** are fields of `Country` in `internal/currency`: `TaxName` ("Sales tax", "VAT"), `TaxNumberLabel` ("PAN/VAT no."), `SuggestedTaxRate` and `TaxByRegistration`. Code asks `Workspace.Tax()` or `currency.TaxFor`; it never tests for a country.
- **A rate is offered, never set.** Nepal's published standard rate, 13%, appears beside the empty rate box. Nothing is saved until the owner saves it. A business not registered for VAT charges none, and until it has a rate its store and customer emails don't mention VAT.
- **The number** is printed on invoices (page and PDF) and receipts when set, and nowhere on the public store.
- **Not covered:** exempt and zero-rated products. One rate applies to the whole sale; product-level tax is #1100.
- **Not claimed:** AumKeeper is not certified by Nepal's Inland Revenue Department and does not claim to meet its invoice or electronic billing rules. A Nepalese accountant must confirm wording, thresholds and exemptions first.

## Adding a currency

1. Add it to `currencies` in `internal/currency/currency.go`: code, name, symbol, decimals and grouping. A currency with three decimals needs wider columns first.
2. Add its country to `countries`, with `Offered` false and its tax defaults.
3. Check its tax, payroll and address rules, then set `Offered`.
