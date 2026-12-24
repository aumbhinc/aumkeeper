# Currency (#1333, #1332)

Founder decision, 22 Dec 2026 (Operation Aum Global, #1332): AumKeeper works in each business's own currency, starting with US dollars and Nepalese rupees. This replaces the USD-only decision of 16 Dec 2026 (#834).

**State now:** owners can be asked for a country at setup and on **Your data** (#1341), but Nepal is not offered yet, so every business is `US` / `USD` and no page mentions countries. Offering it means setting `Offered` on Nepal, and that waits until #1334, #1335, #1337, #1338, #1339 and #1342 are live. Staging can try it earlier with `OFFER_COUNTRIES=NP`.

## Rules

- **One business, one currency.** `workspaces.country` and `workspaces.currency` hold ISO codes.
- **No conversion.** AumKeeper stores no exchange rate and never converts an amount.
- **The currency is fixed once amounts exist.** A database trigger refuses to change it while the business has any price or cost above zero, or any order, invoice, ledger entry, purchase, payroll run or other record of money (`workspace_has_amounts`). So an old number can never be read in a new currency. A migration that adds a table holding a business's amounts adds that table to the function.
- **Records keep their currency (#1338).** Orders, invoices, payments, ledger entries, journals, purchase orders, bills and payroll runs have a `currency`. The database copies it from the business when the row is inserted, refuses a different one, and never lets it change. Code doesn't set it. A new table of financial records gets the same two triggers.
- **Totals across businesses are per currency.** No report adds up money from several businesses today; staff pages only count records. One that does must group by `currency`.
- **Amounts are stored in hundredths** in every currency: `NUMERIC(…,2)` or whole cents.
- **One place prints currency:** `internal/currency`. New code calls `currency.For(ws.Currency).Format(v)` or `.Cents(c)`, and never writes a `$` itself. `render.USD` remains for amounts that are always US dollars and for pages not converted yet (#1334, #1336, #1343).
- **AumKeeper's own prices are always US dollars** (#1343), whatever currency the business uses.
- **One place reads typed amounts:** `Currency.Parse` in `internal/currency/input.go`, in whole hundredths, without floats. It takes the currency's own marks (`Rs`, `Rs.`, `NRs`, `रु`, `₨`, `NPR`), commas in thousands or lakhs, and Devanagari digits. It refuses another currency's mark, so `$50` is never saved as Rs 50. New forms call it. Forms written for US dollars call `Currency.Plain` first, which leaves a US business's text untouched, because those forms disagree about odd input.

## Choosing a country (#1341)

- **The owner chooses a country; the currency follows.** The server accepts only offered countries, whatever a form sends.
- **Setup** suggests Nepal when the device's time zone is Nepal's (`Asia/Kathmandu`, or its older name `Asia/Katmandu`, which many browsers still report). The choice is shown and can be changed.
- **Your data → Country and currency** changes it until the business holds an amount. After that the page says what keeps it fixed. A change clears the state and the tax rate, because both belong to the old country, and sets the time zone when the new country has only one.
- **Address and phone rules** are `Local` in `internal/currency/local.go`: region names, postal codes, phone format. Nepalese numbers are stored as `+977 9812345678`. Customers follow them; staff and document forms still use US rules.
- **Prices already in another currency are entered again (#1530).** A business whose only amounts are product prices, costs and wages can move: `/data/currency` lists each old amount as text beside an empty box, the owner reviews and approves, and one transaction clears every old number, changes the currency and writes the approved ones. A product without a new price becomes a draft. Nothing is pre-filled and no rate is suggested. A sale, invoice, purchase or any other record keeps the currency fixed.

## Tax name, number and rate (#1339)

- **One tax per business.** The owner sets its name, the business's registration number and the rate on **Tax settings** (`/addorder/tax`, linked from the rate on New sale). `workspaces.tax_name` and `tax_number` are `''` until then; `''` for the name means the usual one in the country.
- **Country defaults** are fields of `Country` in `internal/currency`: `TaxName` ("Sales tax", "VAT"), `TaxNumberLabel` ("PAN/VAT no."), `SuggestedTaxRate` and `TaxByRegistration`. Code asks `Workspace.Tax()` or `currency.TaxFor`; it never tests for a country.
- **A rate is offered, never set.** Nepal's published standard rate, 13%, appears beside the empty rate box. Nothing is saved until the owner saves it. A business not registered for VAT charges none, and until it has a rate its store and customer emails don't mention VAT.
- **Prices that already include tax.** `workspaces.prices_include_tax` is the owner's choice for new sales. Tax is then found inside the discounted total, `total × rate / (100 + rate)` rounded half up to a hundredth, and the total is `subtotal − discount`. Otherwise tax is added on top, as it always was. `domain.SaleTax` holds both rules, and the New sale page repeats them in JavaScript.
- **Net sales are always `total − tax`.** Never work them out as `subtotal − discount`: that holds the tax when prices include it. Compare a cost with `SaleTax.Net(price)`, not with the price.
- **Records keep what they had.** An order stores `tax_inclusive` and `tax_name`; its invoice stores `seller_tax_number`. Refunds, receipts and reports read those, so changing the setting never changes a past sale. `NULL` means the record is from an earlier release: it reads the current name and number, which are written onto it before the owner's next change.
- **Refunds of prices that include tax** give back the customer's share of the price paid, and the tax is found inside it (`saleShares`). Parts always add up to the whole sale.
- **Whether costs include VAT is up to the owner.** AumKeeper takes VAT off the price, not off the cost, so a business that reclaims VAT enters costs without it.
- **The number** is printed on invoices (page and PDF) and receipts when set, and nowhere on the public store.
- **Not covered:** exempt and zero-rated products. One rate applies to the whole sale; product-level tax is #1100.
- **Not claimed:** AumKeeper is not certified by Nepal's Inland Revenue Department and does not claim to meet its invoice or electronic billing rules. A Nepalese accountant must confirm wording, thresholds and exemptions first.

## Aum (#1342)

- **Every model request about a business says its country and currency** (`assistant.Business.Prompt`), and prompts name that currency where they ask for an amount. Outside the United States they also ask for no foreign prices, taxes, laws or benchmarks. The website helper has no business and is unchanged.
- **The currency comes from the workspace:** the session for a command, and the database again before any tool runs (`Executor.dispatch`).
- **Tool results carry a currency code.** The command bar writes amounts from `<html data-currency…>` (#1334), and in a photographed invoice's lines it refuses a cost typed with another currency's symbol.
- **Another currency stops and asks.** The model reports the currency a command, invoice or price tag shows. `Business.foreignCurrency` checks that, and any symbol left on a photographed amount, in Go: anything other than the business's own gives a question and no draft or price. A document that shows no currency counts as the business's.
- **What AumKeeper pays for AI stays in US dollars** (#1343).

## Adding a currency

1. Add it to `currencies` in `internal/currency/currency.go`: code, name, symbol, decimals and grouping. A currency with three decimals needs wider columns first. Add how people type it to `typedMarks` in `input.go`.
2. Add its country to `countries`, with `Offered` false, and its address and phone rules to `locals`.
3. Check its tax, payroll and address rules, then set `Offered`.
