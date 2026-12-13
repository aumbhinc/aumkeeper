# Register workflow audit

Audited revision `bd88b50c118fb08f523ba53e66dc69eed3fc91b2` with Go 1.26.12 and disposable PostgreSQL 17.12. All amounts are synthetic USD. These checks exercise the service and repository layers. The receipt and recovery flows were inspected in source. They do not simulate a scanner, a browser disconnect or an external payment processor.

## Repeat the audit

Set `TEST_DATABASE_URL` to a **disposable** database. The tests truncate users and workspaces. Run from the repository root.

```sh
go test -p 1 -race -count=1 -v -run 'TestPOSUsesEachBusinessDate|TestRegister|TestCashDrawerReconciles|TestSaleReversalReconciles|TestFinancialReconciliation' ./internal/repository ./internal/services
```

Each register subtest uses a separate business. Replaying a committed command with its original token models a lost response. Concurrent commands use independent tokens.

## Checkout [#536](https://github.com/aumbhinc/aumkeeper/issues/536)

| Check | Expected | Observed |
| --- | --- | --- |
| Two $10 units, $2 off, 5% tax | $18 revenue, $0.90 tax, $18.90 collected | Matched. Cost was $12 for two $6 units. Stock fell from three to one. |
| $20 cash | $1.10 change, $18.90 drawer increase | Service recorded the change in the payment note. The drawer and ledger each recorded $18.90. |
| Card instead | No cash movement | $18.90 card, $0 cash |
| Underpayment followed by completion and retry | Roll back incomplete checkout and keep one receipt | Stock stayed at three after rejection. Retry identified the original order. Its invoice had one payment. |
| Two registers sell the last unit | One sale succeeds | One insufficient-stock error, zero remaining. Refreshed dashboard showed two orders, $28 sales and $29.40 collected. |
| Balanced journal at commit | One posted sale | **Gap.** Both cash and card runs logged zero journals immediately after checkout. |

To reproduce the journal gap, run the cash subtest and inspect the journal count before the final-unit race. The ledger reads tender events. The first reversal creates the matching sale journal in `postSaleReversal`. Track atomic posting in [#575](https://github.com/aumbhinc/aumkeeper/issues/575) and [#577](https://github.com/aumbhinc/aumkeeper/issues/577). The test checks balance for any postings and logs their count so it tolerates the planned fix.

For UI follow-up, [#401](https://github.com/aumbhinc/aumkeeper/issues/401) and [#145](https://github.com/aumbhinc/aumkeeper/issues/145) cover receipt and release verification. A cashier should restore the saved sale and check the original receipt before starting a replacement. The placed-order lookup uses the original token. An abandoned cart that never submits makes no CreateSale call. The rollback test covers a submitted but incomplete payment.

## Partial returns [#539](https://github.com/aumbhinc/aumkeeper/issues/539)

After the same cash sale, change catalog price to $99 and cost to $42. Return one sellable unit on the sale date and one damaged unit the next day.

| Check | Expected | Observed |
| --- | --- | --- |
| Original payment allocation | Each refund $9 plus $0.45 tax | Both quotes identified the same original payment. Net ledger collections were $9.45 then −$9.45. |
| Sellable return and retry | Restore one unit and pay once | Stock rose from one to two. Retry returned the first reversal ID. |
| Two confirmed requests for the last damaged unit | One success and no restock | One invalid reversal, two total units reversed, two on hand. No refundable balance remained. |
| Revenue and cost | Zero net revenue, retain damaged cost | $0 revenue and $6 cost across both days. The order retained the $10 unit price and both reversals. |

The companion full-refund test rejects unauthorized actors and cross-business access. The receipt handler limits quantities to sold less reversed. Reversal records store the reason and each line's restock choice. The audit verified both reasons and disposition flags against the original cost.

**Customer history gap.** Run the returns subtest and compare its customer sales log with dashboard revenue. The named buyer had one linked order, no unpaid balance and $18.90 in customer activity sales after a complete refund. Activity sums original order totals. If used as net spend, it overstates this buyer by $18.90. Distinguish original purchases from net spend in [#438](https://github.com/aumbhinc/aumkeeper/issues/438). Track reversal history and review work under [#584](https://github.com/aumbhinc/aumkeeper/issues/584) and [#447](https://github.com/aumbhinc/aumkeeper/issues/447).

**Recovery gap.** The receipt instructs staff to return funds before recording the refund. A generic retry message after an uncertain response cannot establish whether external funds moved. Check the original receipt, reversal history and tender provider or cash count first. Never repeat the payout on the strength of an error page. Retry only the recording step with the same request when appropriate. Escalate any mismatch to the owner.

## Drawer close [#540](https://github.com/aumbhinc/aumkeeper/issues/540)

| Check | Expected | Observed |
| --- | --- | --- |
| $100 float, $80 cash, $30 card, $10 cash refund, $5 payout | $165 cash, $30 card | Matched. Sales ledger netted $100 across tenders. Float and payout were excluded from sales. |
| Count $163 | $2 shortage requires explanation | Missing note rejected. Saved close contained the owner email, timestamp, count and explanation. |
| Competing closes and a late sale | Only one close, prior day locked | One close succeeded. The other close and backdated sale returned a closed-day error. |
| Explicit $163 opening and $10 sale at the next date boundary | $173 expected, $10 new income | Matched. Previous expected cash remained $165. |

The companion drawer test checks role rejection, same-token retries, stale summaries, payment deletion and attempted edits to the closed record. Only owners and admins can manage the drawer. The next opening is an explicit count. A shortage does not change revenue. Record corrections on an open day and keep the original close intact.

The boundary test supplies adjacent business dates. The companion POS service test checks the business date for six time zones at one instant. Device clocks were outside the test. Independent manager signoff and an automated carryover check are absent from this path. Review shortages against [#514](https://github.com/aumbhinc/aumkeeper/issues/514) and reconcile daily reports under [#455](https://github.com/aumbhinc/aumkeeper/issues/455).
