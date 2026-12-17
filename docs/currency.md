# Currency (#834)

Owner decision, 16 Dec 2026: the first commercial release runs in US dollars only.

- Every amount is shown and stored as USD (`render.USD`, `formatUSD` in `api/templates.go`). There is no workspace currency setting.
- Keep room for more currencies later: new money code should take amounts and formatting through these helpers, not hard-code a `$` or assume dollars in stored values.
- Existing records in another currency, if any are found, are never converted silently. They are left as they are and raised to the owner.
- Adding a workspace currency is a separate, owner-approved change.
