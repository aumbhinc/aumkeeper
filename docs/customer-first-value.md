# Customer first-value and outcomes playbook

This playbook covers assisted onboarding and weekly follow-up after a business agrees to participate. The [private beta protocol](private-beta.md) covers recruiting, the two-week pilot, and launch gates. The [commercial playbook](commercial-playbook.md) covers outreach and paid conversion.

## Set up one real workflow

1. Ask the owner what they need to do first and what they currently do by hand. Agree on a contact person, check-in time, and which business records or measurements they agree to share. Record that scope in the restricted pilot record.
2. Pick one path together. Use a synthetic workspace to rehearse if needed. Check which workflows are enabled for the business and use the existing [commercial release gate](commercial-release-gate.md) for production and payment approvals.
3. Help the owner prepare only the data needed for that path. For sales, verify a product, its price and starting stock, and the payment method the store actually records. For imports, review the file format, preview the import, and confirm product names, units, prices, and stock on a small sample.
4. Have the owner or their staff complete the workflow in their own workspace. Before ending the session, confirm the result together, record any blocker, and agree on the next action.

| First-value path | Completion evidence |
|---|---|
| **Real sale** | The business completes a real transaction in its workspace and can open the receipt. Confirm the payment record and, for tracked goods, the stock change. A demo, abandoned checkout, draft order, or failed submission does not count. |
| **Inventory import and owner action** | The business imports at least one real product, verifies the successful import against the catalog, and reviews a useful owner action with the operator. Record what was reviewed and what the owner decided to do, for example confirming a low-stock item and deciding whether to reorder it. Uploading a file or opening the dashboard by itself does not complete this path. |

Record the first qualifying path once per business. If the business completes both, use the earlier completion timestamp for time to first value. For the import path, use the time the owner reviews the action. If either piece of evidence is unavailable, keep the outcome unverified.

## Weekly check-in

Keep the first follow-up within two business days of setup when possible. Continue weekly at the agreed time during the pilot. Use the existing [feedback routine](feedback-loop.md) to route product issues.

| Ask or verify | What to record |
|---|---|
| What did the team use AumKeeper for since we last spoke? | The workflow, when it happened, and how it was verified. |
| Where did they have to repeat work or get help? | Staff or owner time, support time, problem category, and whether the job was blocked. |
| Did the result agree with the receipt, counted stock, or expected balance? | The source checked, discrepancies, and who will follow up. |
| What should we compare with the prior week? | The same task, comparable volume, period, any major changes, and the measurement source. |
| Will the team use this again next week? | The agreed next workflow, responsible person, and due date. If the business stops, record their stated reason or mark it unknown. |

## Measurement and evidence

| Metric | Definition and source |
|---|---|
| **Time to first value** | Elapsed hours from workspace creation to the first verified completion above. Use the workspace creation record and the receipt or import-and-review evidence. Report the median for completed businesses alongside the count of completed, pending, and unverified businesses. |
| **Weekly active businesses** | Distinct participating businesses with at least one real operational action in the same seven-day window, such as an order, task completion, rating, or clock-in. Use activity records or a verified check-in when coverage is incomplete. Deduplicate multiple locations when reporting businesses and report locations separately if needed. |
| **Support burden** | Count distinct support cases and track staff minutes spent resolving them, including assisted setup. Report minutes per active business and flag blocked cases separately. Use the support log for the same reporting week. |
| **Churn reasons** | For a business that stops using or cancels AumKeeper, record the owner's stated reason and date. Use categories such as missing workflow, setup effort, reliability, price, switched service, or closed business, with an unknown category for businesses without a response. Reconcile paid cancellations separately with the [revenue scorecard](https://github.com/aumbhinc/aumkeeper/issues/232). |
| **Time outcome** | Compare minutes per completed unit of work before and after, such as per stock count or drawer close. Record sample size and whether the measurement came from an observed session, a time diary, or a customer estimate. Compare total weekly time only when the amount of work was comparable. |
| **Financial outcome** | Use reconciled net sales and historical cost of goods sold for gross profit. Compare matched periods and note changes in volume, price, costs, and staffing. Flag periods with missing cost or reversal data. Where a business shares actual labor costs, record them separately from time measured and label any estimate. See the [transaction contract](transaction-contracts.md). |

Use measured values and their sources in reports. State limits such as a change in transaction volume or missing history alongside the result. Use “time saved” only after measuring comparable work and confirming the calculation. A change in gross profit describes the observed periods. Stronger claims about what caused the change require stronger evidence. Request separate written consent for the exact words and figures before using a customer outcome in marketing.

## Weekly record

Use one restricted record per consenting business and week. Share only de-identified summaries or linked product issues outside the approved team.

- Business ID, week, workflow, workspace creation time, and consent scope
- First-value status, path, completion time, and verification source
- Weekly activity and its source, support cases, support minutes, and blockers
- Baseline and comparison period, units observed, minutes per unit, and data limitations
- Net sales, historical costs, gross profit, and reconciliation status where shared
- Continued use or churn reason, next action, owner, and due date
- Separate publication consent and approved wording if an outcome will be shared
