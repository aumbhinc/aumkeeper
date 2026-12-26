# AumKeeper beside another register

Issue #1677, slice 5. A shop that already has a register keeps it. AumKeeper reads the reports that register makes and says what they mean. It never controls the register, sends it prices or asks for its password.

Status on 25 Dec 2026: slice 1 exists. `/register-report` reads one CSV or Excel report (`internal/posreport`, on top of `internal/sheetimport`), shows what it means and saves nothing. The rest of part B, from keeping reports on, is a proposal.

# A. What registers publicly document

**How this was read.** Public pages only, on 25 Dec 2026. Nobody signed up, signed in or contacted a vendor. The fetch tool summarises each page and sometimes serves a stored copy; the oldest one used was from October 2026. Check the page again before you build on a detail. "Not established" means that no page we could open says it. It doesn't mean the register can't do it. Numbers in brackets point to Sources.

## Modisoft

Modisoft is a register and also a back office that sits on top of other registers.

| Question | What its public pages say |
|---|---|
| Which reports exist | Live sales, receipts from the register, profit and loss through the day, and customizable reports on stock turnover and item popularity [1][2]. There is no public list of reports and none of their columns |
| CSV or Excel export | **Not established.** The pages for convenience stores, back office, stock, integrations and pricing never mention it. Only *tobacco scan data* reports are described as something you "create and download" [3] |
| Emailed or scheduled reports | Only for scan data: reports "accessed automatically with notifications delivered straight to your inbox" [3]. Whether the file is attached, and whether sales reports can do the same: not established |
| API, developer or partner program | Not established. The integrations page names 15 partners and mentions no API and no way to apply [4] |
| Price book | "Manage your entire price book from one centralized" system [1]. Import and export: not established |
| Data coming **in** | Sales are imported from Verifone, Gilbarco, Retalix and Comdata registers [4]. Gilbarco's own list has Modisoft as a back office partner on NAXML 3.4 [5] |
| Data exchanged by email | An invoice service sends Modisoft users a file by email, which they upload with instructions from Modisoft [6] |

One second-hand sign, not from Modisoft: a change in an unrelated public code repository says a real Modisoft **department list** export was named `.xls`, was really an `.xlsx` file, and had title lines above the headings `POS Dept, Department Name, Depart Type, NACS Code, Tax Rate, Min Age, Items` [7]. So some export exists. It says nothing about sales reports.

## Other registers

| Register | Reports | Export | How a report can arrive by itself | Not established |
|---|---|---|---|---|
| **Verifone Commander / Ruby** | PLU, department, category, tax, hourly, summary and others, by shift, day, month and year [8]. PLU and department columns are documented [9] | The reference describes printed reports [9] | Reports go to Verifone's own Commander Central at each period close [10] | File formats, email, and how a back office collects its files |
| **Gilbarco Passport** | Shift close, store close and transaction (PJR) files for a back office [11] | NAXML | File drop. A partner's guide sets Passport to write to a `BoOutBox` folder [11]. Gilbarco lists over 40 back office partners on this interface [5] | How to become a partner. A search also returned a Gilbarco interface document marked confidential; it was left unread and is not used here |
| **NRS** | Item Sales, Details (UPC, date, time), Profit, Graphs, in the paid Advanced Data add-on [12] | Excel or CSV for three of the four [12] | Not established | Exact headings, email, API for sales |
| **Clover** | Item sales by period [13] | "Export sales data"; format not stated. The help pages would not open | API: the owner installs an app and approves reading orders [14]. Bulk export of orders or payments, up to 30 days a request, files deleted after 24 hours [15] | Headings, scheduled email |
| **Square** | Item, category and modifier sales [16] | CSV, and Excel for item sales; the owner picks columns [16][17] | Daily sales summary email to chosen people [17]. API: owner approves `ORDERS_READ` and can revoke it [18][19] | Whether the email has a file attached |
| **Toast** | Item selections, orders, all items, with every field listed [20] | CSV | Nightly files over SFTP, for the business day before, kept seven days; set up through Toast's support [21]. API: the restaurant adds an approved partner, or its own employee makes read-only access [22][23] | Whether an outside service may use the read-only kind |
| **Shopify POS** | Sales by product, variant, vendor, staff, location [24]. Terms are defined [25] | CSV, XML, JSONL, Parquet [26] | API with permissions: orders of the last 60 days by default, older ones with a second permission. Customer data needs Shopify's approval [27] | Scheduled email |
| **Lightspeed X-Series** | Sales summary with revenue, tax, cost, margin, returns [28] | XLSX or CSV [29] | Email daily, weekly or monthly, up to 50 people, on some plans [30] | Attachment or link, file type |
| **Lightspeed R-Series** | Totals, lines (what was sold), item, end of day [31] | CSV [31] | Not established | Headings |

## NACS / Conexxus NAXML

NAXML is the XML convenience stores' registers and back offices exchange. Conexxus gives access to its standards to Gold Level members [32]; version 3.7 is being worked on [33]. An old public draft of version 3.0 [34] shows the shape:

- **Item Sales Movement (ISM):** `POSCode`, `POSCodeFormat`, `POSCodeModifier`, `SalesQuantity`, `SalesAmount`, `DiscountAmount`, `RefundAmount`, `PromotionAmount`, `RegularSellPrice`.
- **Merchandise Code Movement (MCM):** the same by department. **Tax Level (TLM), Fuel Grade (FGM), Miscellaneous Summary (MSM)** cover tax, fuel and payouts.
- **POSJournal (PJR):** one event for each sale, refund or void, with cashier, register and lines.
- **Header:** `StoreLocationID`, `BeginDate`, `EndDate`, `PrimaryReportPeriod`, `ReportSequenceNumberID`.

ISM and MCM hold no customers, only optional register and cashier fields that a reader can leave out. PJR has much more. Read ISM first. Don't build a NAXML reader from the 2000s draft: get a current sample from a shop, and ask the founder whether to join Conexxus.

## Headings the reader should expect

From the pages above. Only Toast's are documented as the fields of the file; the others name what is on the report, and a file's own headings may differ.

| Meaning | Verifone PLU / department | Square | Shopify | Toast items | Lightspeed X |
|---|---|---|---|---|---|
| Code | PLU NUMBER (12 digits + 3-digit modifier) | - | Variant SKU | SKU | - |
| Name | DESCRIPTION | Item name | Product title | Menu Item | - |
| Quantity | ITEMS | Quantity sold | Net quantity | Qty, Item Qty | Items sold |
| Before discounts | GROSS | Gross sales | Gross sales | Gross Price, Gross Amount | - |
| Discounts | DISCOUNTS | - | Discounts | Discnt, Discount Amount | Discounted |
| Refunds and voids | REFUNDS | - | Sales reversals (was Returns) | Void?, Void Qty | Return count |
| Net sales | NET SALES, TOT-SALES | Net sales | Net sales | Net Price, Net Amount | Revenue |
| With tax | - | - | Total sales (adds shipping, duties, fees) | - | Revenue (including tax) |
| Cost | - | - | - | - | COGS |

Traps:
- `CUST` on a Verifone report is a **count of customers**, not a name.
- `% SALES` and `% OF SALES` are shares, not money. `sheetimport.NormalizeHeader` turns them into `sales` and `of sales`.
- `Item Qty (incl voids)` and `Item Qty` stand side by side in Toast's file, as `Revenue (including tax)` and `Revenue` do in Lightspeed's. `NormalizeHeader` drops the brackets, so each pair becomes one key. Compare the full heading first.
- Toast's `Gross Price` and `Net Price` read like unit prices. Its page doesn't say whether they are for one unit or the whole quantity. Compare them with a known total, or ask.
- A CSV from Lightspeed can lose zeros at the start of a code and change codes over 14 characters; it recommends XLSX [29].
- `sheetimport` gives an Excel date as it is shown when the cell has a date format, and as its stored number (`46380`) when it has none. The reader takes both in a date column.
- `Fuel Sales` beside `Inside Sales` are parts of the sales, and `Total Gallons` is not money. The reader asks, or uses the total, instead of taking the first of them.
- Where a file leaves something open that could make profit look too high (is the tax in it, are refunds off, is a cost for one or for the row, does a date stand for a whole week or month, is a row a product or a total), the page says so beside the figures and gives no net profit.

# B. How it works

```text
file, later NAXML or an API
  -> reader (CSV | Excel | NAXML | API)      knows formats, not businesses
  -> posreport.Report                        one shape, personal columns already gone
  -> owner's check                           columns, days, matches, what it replaces
  -> kept import + fingerprint               the record, and undo
  -> daily facts                             one answer for each register and day
  -> dashboard                               labelled "from your register"
```

A reader's only output is `posreport.Report`. Nothing after it may ask which vendor made the file. A new format is a new reader, never a new branch in the figures. A vendor's API reader may know that vendor's field names, but its result is the same record.

## Kept apart from AumKeeper's own books

An imported sale is another system's record. It never becomes a row in `orders`, `stock_movements`, `ledger_entries`, `accounting_*` or `cash_drawer_*`, and it never feeds the views over them. Reasons: the shop's accountant may already post those sales; a report can be re-exported with other figures; and an estimate must never look like a posted entry. Pages show the two sources side by side, each with its name. They aren't added together, because the same sale may be in both.

Each of these needs a founder decision first:

1. Posting reported sales, tax or cost to the ledger.
2. Lowering stock by reported quantities. Until then a stock difference is an estimate: last count, less reported sales, plus receipts.
3. Changing a product's cost or price, or adding products, from a sales report.
4. One combined sales total, or using reported sales in a tax figure or a target.

## Never counting twice

First, name the register. Each kept report belongs to one **source**: one register, or one store if its report covers all registers. The owner names it once. AumKeeper remembers its columns and date order.

| Case | Rule |
|---|---|
| Same file again | The fingerprint is a SHA-256 of the normalized rows, sorted, with a version number, kind and days. File name, sheet, row order and unused columns are left out. Same source and fingerprint, and that import still holds all its days: say "You already added this on 3 July", and save nothing |
| Corrected re-export | Other rows for days that are already kept **replace** those days. They are never added. Before saving, show both totals for each day and ask. Toast says its nightly files don't change after a correction, and that a new export by hand does [21], so this is normal use |
| Overlapping days, rows have dates | Go day by day: new days are added, days in both are replaced, the rest stay |
| Overlapping days, one total for a period | An item report for 1 to 7 July without dates can't be split. It holds all seven days. A new report may replace it only if it covers all of them. Otherwise refuse, and ask for a report with the same days, or one report a day |
| Same receipt number | Normal inside one file, one line for each product: keep all lines, also identical ones, as two colas can be scanned apart. Between files the day rule already covers it. Numbers start over, so a receipt is only the same with the same source, day and number |
| Two shifts, one day | If the receipt numbers differ from those kept, offer "another part of the same day". The owner chooses; the default is replace, which can't double sales |
| Half a day, then the full day | Replaced. If the new one has fewer receipts or lower sales than the one kept, say so first |
| Several stores or registers in one file | If a store or register column has more than one value, ask which source each one is, and save one import for each. `Report` has no field for this yet: add `FieldStore` and `FieldRegister` in slice 2. Slice 1 should say that the file covers several |
| Item report and daily totals for the same days | Two views of the same sales, never summed. Daily totals give the sales figure, item rows give the products, and the difference is shown |

## Checking the figures

- **Stated total against lines.** Show both and the difference, and correct neither. Say what often causes one: rows left out, voids included, tax included, rounding. The dashboard uses the lines, except for the headline when there are daily totals.
- **Days.** List the days between the first and last report that have none, as "No report for 4 July", never as zero sales. An average uses only days with a report.
- **Business day.** Use the day the register gives. Don't move it by time zone: a register can close its day after midnight (Toast's default is 4 a.m. [21]).
- **Register day against the drawer.** Don't compare yet. The drawer holds cash and a sales report also has cards, so the difference would mean nothing. It needs a cash column, which `Report` doesn't have, and the owner to say that this register's cash goes in that drawer.
- **Coverage.** Every profit figure says how much of the sales had a cost. A product without a cost is left out, not counted as free.

## Schema for slice 2 (proposal, no migration here)

| Table | Holds | Keys |
|---|---|---|
| `pos_sources` | Name, store and register label, remembered columns, date order, archived date | `UNIQUE (workspace_id, id)`, unique `(workspace_id, lower(name))` |
| `pos_imports` | Source, kind, file name (200 characters), first and last day, status (`draft`, `kept`, `replaced` once it has lost any day, `undone`), fingerprint and its version, stated total, line total, rows read and skipped, tax-included flag, user, times | `UNIQUE (workspace_id, id)`; unique `(workspace_id, source_id, fingerprint) WHERE status = 'kept'` |
| `pos_import_rows` | Position, first and last day, receipt, code, name, category, quantity in thousandths, net, tax and cost in cents (cost may be NULL), product, how it was matched | `PRIMARY KEY (import_id, position)` |
| `pos_import_days` | Which import counts for a day. A period report claims each of its days | `PRIMARY KEY (workspace_id, source_id, kind, day, part)` |
| `pos_product_links` | The owner's own match of a register code to a product | `UNIQUE (workspace_id, source_id, code)` |

- **The guard is a key, not a query.** Two imports can't both hold a day, even when saved at the same moment. Lock the source row (`FOR UPDATE`), claim the days and insert the rows in one transaction. `sheetimport.MaxRows` (10,050) should make a background worker unnecessary; measure it before deciding. A busy shop's month of receipts can pass that limit, so the message should ask for fewer days.
- **Daily facts** are a query over the rows whose import holds the day. A second stored copy could drift. Store sums only if measurement shows a need.
- **Undo** marks the import `undone` and gives each day back to the newest import that covers it and isn't undone. A period report only gets its days back if all of them are free. Replaced rows stay until retention removes them, or undo could not work.
- **Workspace scoping.** Every table has `workspace_id NOT NULL REFERENCES workspaces ON DELETE CASCADE`. Children use a composite key `(workspace_id, import_id)`, as `product_import_rows` does on the Import 1 branch, so a row can't point at another business. `product_id` is `ON DELETE SET NULL`, and the insert must look the product up inside the same workspace.
- **Deleting a business.** `DeleteWorkspace` needs no new line as long as every reference cascades or sets NULL. A `RESTRICT` would block the delete, as purchase orders once did (#1275). Test it with rows in every table.
- **Data export.** Add all five to `exportQueries`; it's the owner's data. `TestEveryBusinessTableIsExportedOrOmitted` fails until then.
- **Currency.** Rows hold cents, so `pos_import_rows` and `pos_imports` must be added to `workspace_has_amounts` in the same migration. `TestCurrencyLockCoversMoneyTables` looks for columns ending in `cents`.
- **Migration.** New tables only, a 12-digit UTC name and a down file that drops them ([migrations.md](migrations.md)). The previous release doesn't notice them, so code can be rolled back alone.
- **Compared with Import 1** (`202612231645_product_imports`): keep its history page, undo and "what was shown is what is saved" (`revision`). Leave out its lease and worker columns, and its stored `file`: here a draft holds normalized rows, so no personal column is ever stored.
- **Retention** (proposed; the founder decides): unapproved drafts 7 days; receipt lines 13 months, enough for the same month last year, then summed to one row for each product and day; those sums and the import history until the business is deleted. The uploaded file is never kept.

## Reports that arrive by themselves (slice 4)

| | Email address for each business | Upload key for each business | Vendor API, owner approves |
|---|---|---|---|
| Owner's work | Paste an address into the register's report schedule | Run a program on a shop computer | One approval screen |
| Works with | Any register that mails a **file**. None of the pages read confirms an attachment | Folder and SFTP exports, with a helper | One vendor for each build |
| Data quality | Whatever the report has | Same | Best: ids, refunds, times |
| Proof of sender | Weak | The key | Strong, and revocable |
| Our cost | Inbound mail service, new domain records | Endpoint, key pages, and a helper to support | Vendor review and upkeep for each |

Threats, and what each design must do:

| Threat | Answer |
|---|---|
| Spoofed sender | A secret address proves nothing: it leaks in forwards. Require a passing DKIM or DMARC result for a sender the owner approved, and check that our mail provider passes that result on (not established). Mail that fails is dropped without a reply |
| Wrong business | The random address or key alone decides the business, never a store name, subject or text in the file. One address, one source. Store only a hash of a key |
| Replay | The fingerprint and the day rule make a repeat harmless. Also record the message or request id once for each business |
| False figures | Nothing that arrives counts until the owner approves it. It can't replace approved days by itself |
| Zip bomb, huge file | `sheetimport` already limits rows, columns, cell text and unpacked XML. Also limit the message, the number of attachments and reports a day. Never open an archive other than an `.xlsx` |
| Leaked key | It can only add drafts to one source: it reads nothing. Show last use, allow replacing it at once, limit the rate |
| Formulas, links, macros | Read stored values only. Never open a link in a mail, not even "download your report". Escape cells that start with `=`, `+`, `-` or `@` in any CSV we make |
| Text that gives orders | A product name is data. It is escaped on pages and quoted as data to Aum |
| Personal data in transit | Our mail provider would hold whole reports. Delete them after reading. Privacy text needs review first |

**Recommended first step:** no new channel yet. Ship manual upload that remembers the source, so a repeat takes one choice of a file. In that time, ask a few shops to schedule a report to **their own** inbox and note whether a CSV or Excel file is attached or only a link. If files are attached, build the email address, with approval always required. If only links come, email is a dead end. Then the next step is one API, and Square's fits best on paper: the owner approves one read permission and can take it back. A key with a helper program comes last, for file-drop registers. Each needs a security review before code (#1677).

## Privacy

Personal data is dropped **at reading**, before the owner's check, the fingerprint, a draft or a log:

- Columns for customer, cashier, server, tab name, phone, email, address, loyalty or card are never read into `Line`. `Report.Ignored` may name the heading, never a value.
- A run of 15 or 16 digits that passes the Luhn check, as card numbers do, and email addresses are removed from names and categories. The code column is exempt: barcodes are long numbers too, a Verifone PLU has 15 digits, and some pass by chance.
- Skipped rows are reported by row number and reason, without their contents. Errors and logs hold counts only.
- Sales by cashier are out of scope. A report about staff needs its own decision.

## Where Modisoft fits

Nothing public lets us build a Modisoft connection. What can work now is the general path: the owner opens a sales report in the back office, exports it if there is an export button, and uploads the file. AumKeeper reads it by its headings. Because the back office also collects sales from Verifone and Gilbarco registers, one such file may serve shops with those too.

Expect a file called `.xls` that is really `.xlsx` (read by content, never by name), and title lines above the headings. If it is a true old `.xls` or a PDF, the reader already says what to save instead.

What the shop owner can ask Modisoft's support (we contact nobody without the founder's word):

1. Which sales reports export to Excel or CSV: item sales, daily totals, receipts? Can one have UPC, quantity, net sales, tax and **cost**, with a date on each row?
2. Can that report be emailed every day with the file attached?
3. Are net sales before tax and after discounts? Do quantities include refunds and voids?
4. When does the business day end, and does a correction change earlier days?
5. Is there an API or partner agreement that lets an owner share read-only sales with another service? What does it cost?

One real item sales export, with any personal data removed by the owner, would settle more than all of these pages.

# Sources

Read 25 Dec 2026.

1. Modisoft, convenience: https://www.modisoft.com/convenience/
2. Modisoft, stock: https://www.modisoft.com/inventory-management/ (also read: https://www.modisoft.com/insights/ and https://www.modisoft.com/pricing/)
3. Modisoft, scan data: https://modisoft.com/convenience/scan-data/
4. Modisoft, integrations: https://www.modisoft.com/integrations/
5. Gilbarco, Passport partners SP-3027 (14 Nov 2024): https://docs.gilbarco.com/gold/download.cfm?doc_id=33&warning=0
6. Fintech, integrating with Modisoft: https://knowledge.fintech.com/retailer-kb/integrating-with-modisoft
7. Third party, not Modisoft: https://github.com/dinerobook/cambio-express/pull/1051
8. Verifone, Commander reports list: https://docs.verifone.com/petroleum-docs/petro-and-c-store/commander-and-integrated-pos/manuals/verifone-commander-reports-list
9. Verifone, Commander reference 57.02, reports: https://docs.verifone.com/cug-57.02/commander-user-reference-57.02/reports
10. Verifone, Commander Central: https://docs.verifone.com/petroleum-docs/petro-and-c-store/commander-central/commander-central-user-guide/reports/commander-reports
11. Third party, LottoShield, Passport setup: https://help.lottoshield.com/en/gilbarco-passport-backoffice-configuration
12. NRS, Advanced Data: https://nrsplus.com/advanced-data/
13. Clover, reports FAQ: https://docs.clover.com/dev/docs/merchant-dashboard-and-reports-faqs
14. Clover, permissions: https://docs.clover.com/dev/docs/permissions
15. Clover, merchant data export: https://docs.clover.com/dev/docs/exporting-merchant-data
16. Square, item sales: https://squareup.com/help/us/en/article/8363-view-item-category-and-modifiers-sales-reports
17. Square, print, export or email: https://squareup.com/help/ie/en/article/8362-print-export-or-email-your-reports
18. Square, OAuth: https://developer.squareup.com/docs/oauth-api/overview
19. Square, search orders: https://developer.squareup.com/reference/square/orders-api/search-orders
20. Toast, export fields: https://doc.toasttab.com/doc/platformguide/adminDataExportFieldReference.html
21. Toast, nightly export: https://support.toasttab.com/en/article/Automated-Nightly-Data-Export-1492723819691
22. Toast, partner access: https://doc.toasttab.com/doc/devguide/apiPartnersGettingAccessibleRestaurants.html
23. Toast, standard access requirements: https://doc.toasttab.com/doc/devguide/devApiAccessRequirements.html
24. Shopify, retail sales reports: https://help.shopify.com/en/manual/reports-and-analytics/shopify-reports/report-types/default-reports/retail-sales-reports
25. Shopify, sales terms: https://help.shopify.com/en/manual/reports-and-analytics/shopify-reports/report-types/default-reports/sales-report
26. Shopify, export reports: https://help.shopify.com/en/manual/reports-and-analytics/shopify-reports/report-types/custom-reports/export-reports
27. Shopify, access scopes: https://shopify.dev/docs/api/usage/access-scopes
28. Lightspeed X, sales summary: https://x-series-support.lightspeedhq.com/hc/en-us/articles/25534089010715-Using-the-sales-summary-report
29. Lightspeed X, exporting: https://x-series-support.lightspeedhq.com/hc/en-us/articles/25534147956123-Exporting-your-reporting-data-from-Retail-POS-X-Series
30. Lightspeed X, scheduling: https://x-series-support.lightspeedhq.com/hc/en-us/articles/25534083877915-Scheduling-reports
31. Lightspeed R, about reports: https://retail-support.lightspeedhq.com/hc/en-us/articles/228841987-About-reports
32. Conexxus, POS/back office standards: https://conexxus.org/posback-office-standards
33. Conexxus, committee: https://conexxus.org/groups/pos-back-office-committee
34. NACS, POS/back office 3.0 draft: https://www.coverpages.org/NACS-posbackfinaldraft30.pdf
