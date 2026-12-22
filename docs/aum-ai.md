# Aum AI: customer compassion and founder action intelligence

Founder orders #1201 (Aum AI) and #1199 (Operation Aum Compassion). Builds on the
Customer Success Command Center (#1195). Code: `internal/aumai`.

## What is on this branch (slice 1)

| Step of the loop | Status |
|---|---|
| **Detect** verified friction from each business's own records, every minute | Done. Codes: `orders_waiting` (critical), `nobody_can_order`, `plan_past_due`, `no_progress` (high), `store_empty` (routine) |
| **Deduplicate**: one open incident per business and problem | Done (partial unique index) |
| **Who acts**: engineering, founder or business owner, with the exact minimum action, recommendation, risk and "resolved when" | Done (`rules` in `aumai.go`) |
| **Critical checkpoints** every 2 minutes while active, every 15 after the first hour | Done. Recorded on the incident and logged with the incident id only |
| **Action Required inbox** at `/admin/success`: founder decisions and critical incidents first; acknowledge or close as an exception | Done. Closing changes only the incident, and the exception holds while the problem persists; it is lifted once a run no longer finds the problem, so a later return counts as a recurrence |
| **Verify outcome**: an incident is resolved as `verified_cleared` only when the records no longer show it | Done. A truncated load never clears anything |
| **Metrics**: open, critical, resolved in 7 days, mean time to resolve, recurrence in 7 days | Done (shown on the inbox) |
| **Sanitized GitHub issue** for engineering incidents | Draft only, shown on the inbox. Filing needs the founder action below |
| Owner feedback, failed-workflow and error signals as inputs | Next slice |
| Founder notifications outside the page (email or push) | Next slice, needs the founder action below |
| Agent dispatch from an issue, fix, review, deploy | Existing governance (AGENTS.md, #776); Aum AI links the issue and verifies the outcome |

## Privacy and limits

- Incidents hold the workspace id, a code and counts. No names, emails, phone numbers or order contents in incidents, logs or issue drafts. The business name is joined in only on the founder's page. An issue draft, meant for a public repository, names only the incident number, never the business or its id.
- No AI model is called, nothing is sent to customers, nothing is posted to GitHub, and no billing, publishing or deploy action is taken.
- One machine runs detection at a time (advisory lock 727201). `AUM_AI_DISABLED=true` turns it off.

## Founder actions this needs

1. **Automatic issue filing:** a GitHub token limited to creating issues in `aumbhinc/aumkeeper` (fine-grained, Issues: write only), stored as a Fly secret. Until then drafts stay on the page.
2. **Notifications outside the page:** choose the channel (email to the founder address, or push) for critical incidents. No customer data goes in a notification.
3. **Owner outreach:** `orders_waiting` and `no_progress` recommend contacting the owner; that needs your approval each time, and the owner's consent to be contacted.
