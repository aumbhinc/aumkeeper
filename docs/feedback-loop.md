# The feedback loop

How AumKeeper turns what customers say into a better product, every week.

```
 Listen ──▶ Triage ──▶ Build ──▶ Ship ──▶ Tell them ──▶ Measure
   ▲                                                      │
   └──────────────────────────────────────────────────────┘
```

## 1. Listen: where feedback comes from

| Source | Where it lands |
| --- | --- |
| **In-app button** ("Send feedback" on every page) | `/admin/feedback` and an email to `FEEDBACK_EMAIL` (or `SALES_EMAIL`) |
| **Beta check-ins** (day 3 and day 10) | Notes → GitHub issue with the *Customer feedback* template |
| **Support email** | GitHub issue with the *Customer feedback* template |
| **Specialist visits** (on-site plan) | Specialist files a *Customer feedback* issue after each visit |
| **Activation numbers** (issue #57) | Where people stop: signed up → staff → task → rating → order → paid |

## 2. Triage: every Monday, 30 minutes

1. Open `/admin/feedback?status=new`.
2. For each item, pick one:
   - **Planned:** it's a real problem or a good idea. Find or create the GitHub issue, label it `feedback`, paste the link, set *Planned*.
   - **Done:** already fixed, or answered with help.
   - **Declined:** doesn't fit the promise ("know your team is doing the work"). Write a one-line reason in the note.
3. Reply to anyone with a problem within 1 business day, even if it's just "we're on it".
4. Count repeats. Three people asking for the same thing beats one loud request.

### How to rank

Score each `feedback` issue:

- **Pain** (1–3): annoying, slows them down, or blocks them / loses data or money.
- **Reach** (1–3): one shop, a few, or most shops.
- **Fit** (0–2): off-promise, nice to have, or core to "know your team is doing the work".
- **Effort** (1–3): hours, days, or weeks.

**Priority = Pain × Reach × Fit ÷ Effort.** Work top-down. Bugs that lose data or money skip the queue.

## 3. Build and ship: weekly

- Ship at least **one fix that came from feedback every week**.
- Small pull requests that close an issue (`Closes #123`). CI must pass.
- Merge to `main` deploys.

## 4. Tell them: close the loop

When a `feedback` issue ships:

1. Set the feedback item to *Done* and add a note ("Shipped Dec 15, emailed Ann").
2. Email the person: what changed and thanks. People who see their idea ship become your best references.
3. Add customer-visible changes that shipped to the weekly **What's new** section in Help (`/help#whats-new`). Add the newest dated entry to `api/templates/help.html` and keep previous weeks below it. The owner reviews the notes before the merge deploys them.
4. Include relevant changes in a short monthly "What's new" email to all customers.

## 5. Measure: is it working?

Review on the first Monday of each month:

- **Activation:** % of new workspaces that rate their first task within 7 days.
- **Weekly active workspaces** (any task, rating, order or clock-in that week).
- **Trial → paid** conversion.
- **Feedback turnaround:** days from *New* to a reply, and from *Planned* to *Done*.
- **One question every 30 days** (in-app): "How would you feel if you could no longer use AumKeeper?" Aim for 40%+ "very disappointed".

## Beta check-in script (15 minutes)

1. Walk me through the last time you opened AumKeeper. What were you trying to do?
2. What was harder than it should have been?
3. What did you expect to find that wasn't there?
4. If AumKeeper disappeared tomorrow, what would you use instead?
5. Who else at your business should be using it, and why aren't they?

Write down their words, not your summary. File each distinct point as its own issue.
