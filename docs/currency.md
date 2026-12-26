# Currency (#1333, #1332)

Founder decision, 22 Dec 2026 (Operation Aum Global, #1332): AumKeeper works in each business's own currency, starting with US dollars and Nepalese rupees. This replaces the USD-only decision of 16 Dec 2026 (#834).

**State now:** owners can be asked for a country at setup and on **Your data** (#1341), but Nepal is not offered yet, so every business is `US` / `USD` and no page mentions countries. Offering it means setting `Offered` on Nepal, and that waits until #1334, #1335, #1337, #1338, #1339 and #1342 are live. Staging can try it earlier with `OFFER_COUNTRIES=NP`.

## Rules

- **One business, one currency.** `workspaces.country` and `workspaces.currency` hold ISO codes.
- **No conversion.** AumKeeper stores no exchange rate and never converts an amount.
- **The currency is fixed once amounts exist.** A database trigger refuses to change it after the business has a product, order, invoice, ledger entry, purchase, payroll run or any other priced record (`workspace_has_amounts`). A migration that adds a table holding a business's amounts adds that table to the function.
- **Amounts are stored in hundredths** in every currency: `NUMERIC(…,2)` or whole cents.
- **One place prints currency:** `internal/currency`. New code calls `currency.For(ws.Currency).Format(v)` or `.Cents(c)`, and never writes a `$` itself. Store pages, order messages and stock notes call `.Plain(c)`: they always wrote US dollars without separators, and US text does not change. `render.USD` remains for amounts that are always US dollars and for pages not converted yet (#1334, #1336, #1343).
- **AumKeeper's own prices are always US dollars** (#1343), whatever currency the business uses. Plan prices, plan orders, invoices and receipts, pricing notices and AI spending are written with `currency.PlatformFor(ws.Currency)`: `$` for a US dollar business and `US$` otherwise. Public pages have no business and show `$`.

- **One place reads typed amounts:** `Currency.Parse` in `internal/currency/input.go`, in whole hundredths, without floats. It takes the currency's own marks (`Rs`, `Rs.`, `NRs`, `रु`, `₨`, `NPR`), commas in thousands or lakhs, and Devanagari digits. It refuses another currency's mark, so `$50` is never saved as Rs 50. New forms call it. Forms written for US dollars call `Currency.PlainTyped` first, which leaves a US business's text untouched, because those forms disagree about odd input.

## Tax name, number and rate (#1339)

- **One tax per business**, at one rate unless a product has a category (#1536). The owner sets its name, the business's registration number and the rate on **Business settings** (`/settings/business`, below). `workspaces.tax_name` and `tax_number` are `''` until then; `''` for the name means the usual one in the country.
- **Country defaults** are fields of `Country` in `internal/currency`: `TaxName` ("Sales tax", "VAT"), `TaxNumberLabel` ("PAN/VAT no."), `SuggestedTaxRate` and `TaxByRegistration`, and for Business settings (below) `RateNote`, `YearMonth`, `YearDay`, `YearNote` and `AccountantNote`. Code asks `Workspace.Tax()` or `currency.TaxFor`; it never tests for a country.
- **A rate is offered, never set.** Nepal's published standard rate, 13%, appears beside the empty rate box. Nothing is saved until the owner saves it. A business not registered for VAT charges none, and until it has a rate its store and customer emails don't mention VAT.
- **Prices that already include tax.** `workspaces.prices_include_tax` is the owner's choice for new sales. Tax is then found inside the discounted total, `total × rate / (100 + rate)` rounded half up to a hundredth, and the total is `subtotal − discount`. Otherwise tax is added on top, as it always was. `domain.SaleTax` holds both rules, and the New sale page repeats them in JavaScript.
- **Net sales are always `total − tax`.** Never work them out as `subtotal − discount`: that holds the tax when prices include it. Compare a cost with `SaleTax.Net(price)`, not with the price.
- **Records keep what they had.** An order stores `tax_inclusive` and `tax_name`; its invoice stores `seller_tax_number`. Refunds, receipts and reports read those, so changing the setting never changes a past sale. `NULL` means the record is from an earlier release: it reads the current name and number, which are written onto it before the owner's next change.
- **Refunds of prices that include tax** give back the customer's share of the price paid, and the tax is found inside it (`saleShares`). Parts always add up to the whole sale.
- **Whether costs include VAT is up to the owner.** AumKeeper takes VAT off the price, not off the cost, so a business that reclaims VAT enters costs without it.
- **The number** is printed on invoices (page and PDF) and receipts when set, and nowhere on the public store.
- **Products taxed differently** have a tax category, below.
- **Not claimed:** AumKeeper is not certified by Nepal's Inland Revenue Department and does not claim to meet its invoice or electronic billing rules. A Nepalese accountant must confirm wording, thresholds and exemptions first.

## Business settings (#1535)

`/settings/business` is the one place an owner sets tax, pricing and the financial year. `internal/domain/finance.go` holds the engine: `FinanceSettings`, its `Findings` and `ChangeFindings`, and `SaleExamples`, which price through `domain.PriceSale`. It names no country: suggestions and notes come from the country's profile.

- **Who.** Owners, and an admin an owner has allowed (`workspace_members.finance_settings`). This covers the rate on New sale too. `financeActor` checks it in the database at every save. Being removed, or made a member, ends the permission.
- **One recorded path.** Only `internal/repository/finance_repo.go` writes the tax columns of `workspaces` and `business_finance_settings`; a test enforces it. Each changed field is a row in `business_finance_changes`, which can't be edited, with the old and new value.
- **Nothing silent.** A change to what customers pay is shown and needs a second press. A page older than the last change can't save (`version`). A rate saved from New sale, or a change of country, clears the confirmation.
- **A sale with no tax when prices include it** (`no_tax_price`). `keep` leaves the shelf price; `reduce` takes off the tax inside it. `SaleTax.Exempt` and `NoTaxReduces` carry it into `PriceSale`. The order keeps the amount in `tax_removed`, which is part of `discount`, so `total = subtotal − discount` still holds.
- **Financial year.** A month and a day. Nepal's Shrawan 1 moves in the Gregorian calendar, so July 17 is offered as 2026's date with a note to confirm it each year. It sets the "this year's report" link and appears in the summary; no report closes on it.

## Tax on purchases (#1538)

The owner chooses on Business settings (`purchase_tax`): `unset` (bills have one total, all of it cost: how every business starts), `recoverable` (claimed back) or `in_cost` (not claimed back). AumKeeper doesn't decide which applies, and doesn't split a partly claimable tax or handle exempt sales: an accountant does.

- **Two separate events.** Receiving a delivery sets stock and the averaged product cost from the typed cost, and posts nothing. The supplier's bill posts the ledger. They agree only when costs are typed on the same basis as the bill's cost, so every cost box says "without" or "with" tax once a treatment is chosen.
- **A bill** stores `tax_cents` (typed from the paper bill, `NULL` if not entered, never filled in) and `tax_treatment`, the setting when it was recorded. Recoverable: Dr 1160 total less tax, Dr 1205 Tax recoverable on purchases, Cr 2100 total. In cost: Dr 1160 total, Cr 2100 total. The form sends back the treatment it showed; if the setting has changed, the bill is refused.
- **Received against billed** compares the bill without its claimable tax. A gap of exactly the tax means costs were probably typed the other way: the order page says so, and nothing is corrected for the owner.
- **Vendor credits** (`VendorCredit.TaxCents`) give tax back to 1205, never more than the bill still holds. There is no page for credits yet.
- **The report** (`accounting.TaxOnBooks`, on Reports) is 2130 beside 1205 from posted journals, by posting date. Anything else on those accounts is shown on its own line, so it always equals the ledger. It is not a tax return.
- **Not covered:** income and expense entries (`ledger_entries`) post no journals, so they record no tax.

## Choosing a country (#1341)

- **The owner chooses a country; the currency follows.** The server accepts only offered countries, whatever a form sends.
- **Setup** suggests Nepal when the device's time zone is Nepal's (`Asia/Kathmandu`, or its older name `Asia/Katmandu`, which many browsers still report). The choice is shown and can be changed.
- **Your data → Country and currency** changes it until the business holds an amount. After that the page says why it is fixed. A change clears the state, the tax rate and the tax registration answer, because they belong to the old country, and sets the time zone when the new country has only one.
- **Address and phone rules** are `Local` in `internal/currency/local.go`: region names, postal codes, phone format. Nepalese numbers are stored as `+977 9812345678`. Customers follow them; staff and document forms still use US rules.
- **Prices already in dollars are never relabelled.** Moving a business that has priced products to another currency is not possible yet.

## Tax categories (#1536)

An owner can define ways of taxing products other than the standard rate on `/settings/business/tax-categories`: a name, a kind (`taxable` at a rate, `zero_rated` or `exempt`) and, for a taxable one, the rate. `products.tax_category_id` picks one; NULL is the standard rate. AumKeeper creates none and never suggests which products belong in one.

- **One rate is one sale.** `internal/domain/line_tax.go` groups a sale's lines by kind and rate. The order discount is shared among the groups by running totals, and each group is then taxed, stored and refunded exactly as a one-rate sale always was. So a business with no categories is unchanged to the cent; `TestOneRateIsUnchanged` holds it to a frozen copy of the old arithmetic. The New sale page repeats the rule in JavaScript, and `TestNewSaleMixedRatesInBrowser` runs that code against the server's.
- **Groups go highest rate first**, not in the order rung up, so the same basket always comes to the same total.
- **"No tax" on the whole sale** still wins over every category.
- **Each line keeps its tax** in `order_items`: category name, kind, rate, and its share of net sales and tax in cents. A refund gives back the line's own net and tax (`domain.ShareSale`), kept on `sale_reversal_items`. NULLs mean an order from before this, or from the previous release during a deploy: it reads as one group at `orders.tax_rate`. The view `sale_tax_lines` does this for SQL. `orders.tax_rate` is the one rate of every line, or the standard rate when they differ: print `Order.TaxLines`, not `tax_rate`.
- **Changing a category affects new sales only.** It takes the same workspace lock a sale does, needs the financial settings permission, and goes in the settings history. A category in use can't be retired; none is ever deleted.
- **A quote is for the tax it showed.** Online checkout and Aum's drafts are refused if an item's rate or kind changed, even when the total didn't. A counter sale, parked or not, is refused when the payment no longer matches the total.
- **The report** `/executive/tax` splits the sales, invoices, refunds and voids posted to Sales tax payable (2130) by rate, and says if they don't add up to the account. It counts an invoice on its issue date. The accountant's sales file counts orders handed over, so the two differ while an invoiced order is still open.
- **Rolling back the code** once a business has categories would sell everything at the standard rate, and refund a mixed sale's lines by proportion. Fix forward instead. The down migration refuses.
- **Not covered:** a category column in the CSV import, tax on shipping, compound taxes and US jurisdiction lookup.

## Aum (#1342)

- **Every model request about a business says its country and currency** (`assistant.Business.Prompt`), and prompts name that currency where they ask for an amount. Outside the United States they also ask for no foreign prices, taxes, laws or benchmarks. The website helper has no business and is unchanged.
- **The currency comes from the workspace:** the session for a command, and the database again before any tool runs (`Executor.dispatch`).
- **Tool results carry a currency code.** The command bar writes amounts from `<html data-currency…>` (#1334), and in a photographed invoice's lines it refuses a cost typed with another currency's symbol.
- **Another currency stops and asks.** The model reports the currency a command, invoice or price tag shows. `Business.foreignCurrency` checks that, and any symbol left on a photographed amount, in Go: anything other than the business's own gives a question and no draft or price. A document that shows no currency counts as the business's.
- **A sign means the business's currency only if that currency uses it.** `Signs` in `internal/currency` says which do: in an NPR business `Rs` means NPR and `$` never does; in a USD business the reverse. The prompts are written from it (`Business.currencyRule`).
- **The owner's own words are checked too.** For a sale or an invoice, `Currency.ForeignIn` looks in the typed command and the pasted invoice for another currency's sign, code or name next to a number (`$50`, `50 USD`, `C$20`, `€5`), whatever the model reported. Names and SKUs from the catalog that hold another currency's mark are skipped, whether or not a number is in them (`Currency.NamesOther`), so "Sell 2 euro plug adapters" with *Euro plug adapter* in the catalog is a sale, not 2 euros; a name that is nothing but a mark (*Euro*) hides nothing. `RS 232` and `RS232` are read as model names unless the words around them show a price.
- **A price tag in another currency leaves the price blank and asks**, on the product form and when going online.
- **What AumKeeper pays for AI stays in US dollars** (#1343).

## Adding a currency

1. Add it to `currencies` in `internal/currency/currency.go`: code, name, symbol, signs, decimals and grouping. A currency with three decimals needs wider columns first. Add how people type it to `typedMarks` in `input.go`.
2. Add its country to `countries`, with `Offered` false and its tax defaults, and its address and phone rules to `locals`.
3. Check its tax, payroll and address rules, then set `Offered`.
