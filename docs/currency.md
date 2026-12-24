# Currency (#1333, #1332)

Founder decision, 22 Dec 2026 (Operation Aum Global, #1332): AumKeeper works in each business's own currency, starting with US dollars and Nepalese rupees. This replaces the USD-only decision of 16 Dec 2026 (#834).

**State now:** the foundation only. Every business is `US` / `USD`, and owners cannot choose anything else yet. Nepal is registered but not offered until #1341.

## Rules

- **One business, one currency.** `workspaces.country` and `workspaces.currency` hold ISO codes.
- **No conversion.** AumKeeper stores no exchange rate and never converts an amount.
- **The currency is fixed once amounts exist.** A database trigger refuses to change it after the business has a product, order, invoice, ledger entry, purchase, payroll run or any other priced record (`workspace_has_amounts`). A migration that adds a table holding a business's amounts adds that table to the function.
- **Amounts are stored in hundredths** in every currency: `NUMERIC(…,2)` or whole cents.
- **One place prints currency:** `internal/currency`. New code calls `currency.For(ws.Currency).Format(v)` or `.Cents(c)`, and never writes a `$` itself. `render.USD` remains for amounts that are always US dollars and for pages not converted yet (#1334, #1336, #1343).
- **AumKeeper's own prices are always US dollars** (#1343), whatever currency the business uses.

## Tax name, number and rate (#1339)

- **One tax per business.** The owner sets its name, the business's registration number and the rate on **Business settings** (`/settings/business`, below). `workspaces.tax_name` and `tax_number` are `''` until then; `''` for the name means the usual one in the country.
- **Country defaults** are fields of `Country` in `internal/currency`: `TaxName` ("Sales tax", "VAT"), `TaxNumberLabel` ("PAN/VAT no."), `SuggestedTaxRate` and `TaxByRegistration`, and for Business settings (below) `RateNote`, `YearMonth`, `YearDay`, `YearNote` and `AccountantNote`. Code asks `Workspace.Tax()` or `currency.TaxFor`; it never tests for a country.
- **A rate is offered, never set.** Nepal's published standard rate, 13%, appears beside the empty rate box. Nothing is saved until the owner saves it. A business not registered for VAT charges none, and until it has a rate its store and customer emails don't mention VAT.
- **Prices that already include tax.** `workspaces.prices_include_tax` is the owner's choice for new sales. Tax is then found inside the discounted total, `total × rate / (100 + rate)` rounded half up to a hundredth, and the total is `subtotal − discount`. Otherwise tax is added on top, as it always was. `domain.SaleTax` holds both rules, and the New sale page repeats them in JavaScript.
- **Net sales are always `total − tax`.** Never work them out as `subtotal − discount`: that holds the tax when prices include it. Compare a cost with `SaleTax.Net(price)`, not with the price.
- **Records keep what they had.** An order stores `tax_inclusive` and `tax_name`; its invoice stores `seller_tax_number`. Refunds, receipts and reports read those, so changing the setting never changes a past sale. `NULL` means the record is from an earlier release: it reads the current name and number, which are written onto it before the owner's next change.
- **Refunds of prices that include tax** give back the customer's share of the price paid, and the tax is found inside it (`saleShares`). Parts always add up to the whole sale.
- **Whether costs include VAT is up to the owner.** AumKeeper takes VAT off the price, not off the cost, so a business that reclaims VAT enters costs without it.
- **The number** is printed on invoices (page and PDF) and receipts when set, and nowhere on the public store.
- **Not covered:** exempt and zero-rated products. One rate applies to the whole sale; product-level tax is #1100.
- **Not claimed:** AumKeeper is not certified by Nepal's Inland Revenue Department and does not claim to meet its invoice or electronic billing rules. A Nepalese accountant must confirm wording, thresholds and exemptions first.

## Business settings (#1535)

`/settings/business` is the one place an owner sets tax, pricing and the financial year. `internal/domain/finance.go` holds the engine: `FinanceSettings`, its `Findings` and `ChangeFindings`, and `SaleExamples`, which price through `domain.PriceSale`. It names no country: suggestions and notes come from the country's profile.

- **Who.** Owners, and an admin an owner has allowed (`workspace_members.finance_settings`). This covers the rate on New sale too. `financeActor` checks it in the database at every save. Being removed, or made a member, ends the permission.
- **One recorded path.** Only `internal/repository/finance_repo.go` writes the tax columns of `workspaces` and `business_finance_settings`; a test enforces it. Each changed field is a row in `business_finance_changes`, which can't be edited, with the old and new value.
- **Nothing silent.** A change to what customers pay is shown and needs a second press. A page older than the last change can't save (`version`). A rate saved from New sale clears the confirmation.
- **A sale with no tax when prices include it** (`no_tax_price`). `keep` leaves the shelf price; `reduce` takes off the tax inside it. `SaleTax.Exempt` and `NoTaxReduces` carry it into `PriceSale`. The order keeps the amount in `tax_removed`, which is part of `discount`, so `total = subtotal − discount` still holds.
- **Financial year.** A month and a day. Nepal's Shrawan 1 moves in the Gregorian calendar, so July 17 is offered as 2026's date with a note to confirm it each year. It sets the "this year's report" link and appears in the summary; no report closes on it.
- **Aum explains, never changes** (#1539). When someone who may change these settings asks about them, Ask Aum gets what is saved, the worked examples and the findings, from the same functions as the page (`settingsFacts`). It has no tool that writes them.
- **Not offered yet.** How tax on purchases is treated (`purchase_tax`): the column exists, and the page says bills don't record it, until #1538.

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
2. Add its country to `countries`, with `Offered` false and its tax defaults.
3. Check its tax, payroll and address rules, then set `Offered`.
