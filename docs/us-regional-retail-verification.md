# U.S. regional retail verification

Release evidence for [#145](https://github.com/aumbhinc/aumkeeper/issues/145) and [#411](https://github.com/aumbhinc/aumkeeper/issues/411). The checks ran on December 12, 2026, using Go 1.27.5 on macOS arm64 (historical evidence: `go.mod` now says Go 1.26.12, so the toolchain differs from the one used here) and a disposable PostgreSQL 15.2 instance with application migrations applied.

The fixtures use a $40.00 item, one customer, and one cash sale per workspace. Rates are synthetic inputs to the existing tax setting. ZIP values exercise formatting and storage.

| Workspace zone | Business date at 06:15 UTC on March 8, 2026 | March 8 / November 1 local day | Customer ZIP | Configured rate | Receipt tax / total |
|---|---|---|---|---|---|
| America/New_York | March 8 | 23 h / 25 h | 02108 | 1.125% | $0.45 / $40.45 |
| America/Chicago | March 8 | 23 h / 25 h | 78701-1234 | 2.25% | $0.90 / $40.90 |
| America/Denver | March 7 | 23 h / 25 h | 80202 | 3.375% | $1.35 / $41.35 |
| America/Los_Angeles | March 7 | 23 h / 25 h | 94102-1234 | 4.5% | $1.80 / $41.80 |
| America/Anchorage | March 7 | 23 h / 25 h | 99501 | 5.625% | $2.25 / $42.25 |
| Pacific/Honolulu | March 7 | 24 h / 24 h | 96813-1234 | 0% | $0.00 / $40.00 |

- [Checkout date selection](../internal/services/order_service_test.go) passed with an injected UTC clock. Each zone used its local date for checkout and collection.
- [Executive report day windows](../internal/services/report_service_test.go) passed for both clock changes, including the exact UTC start and end of each local day. Honolulu stayed at 24 hours.
- [Retail integration](../cmd/myapp/us_regional_retail_test.go) passed in all six workspaces. The customer form service stored both ZIP formats, preserved the leading zero in the Eastern fixture, and rejected a four-digit ZIP. Checkout recorded the configured tax and rendered the expected total. Using the fixture's explicit sale date, the report included the sale and tax on that date and excluded both from the adjacent days. Cash collection appeared in the window covering the local collection date.

No defects were found in these scenarios. ZIP verification covers syntax and storage. The synthetic rates exercise arithmetic and receipt rendering.
