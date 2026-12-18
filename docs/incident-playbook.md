# Incident playbook

Tracking: #614. One page for when production is broken. The monthly checks that keep it working are in [operations-routine.md](operations-routine.md).

Production: web app `aumkeeper-icy-smoke-5765` (two machines, `dfw`) at https://aumkeeper.com. Database: unmanaged Fly Postgres app `aumkeeper-db` (one machine, daily volume snapshots kept 5 days, no WAL backups) ([database-recovery.md](database-recovery.md)).

## 1. How you find out

| Signal | Means | Set up in |
|---|---|---|
| Email `[aumkeeper.com alert] …` | A panic or 5xx in the app. Includes the request ID. At most 1 per problem per 10 min and 10 per hour per machine. | [monitoring.md](monitoring.md), `ALERT_EMAILS` |
| Failed **Production uptime** workflow email from GitHub | `/`, `/healthz` or `/readyz` failed from outside. Scheduled every 10 minutes, but GitHub runs scheduled workflows best effort: it ran this one 19 times from 9 to 18 Dec 2026 (about twice a day), so it is not an outage alarm | `.github/workflows/uptime.yml` |
| Outside uptime monitor on `/readyz` (email/SMS) | App or database unreachable | Owner step in #45 |
| Failed **CI / Deploy** run, or the deploy alert email | A deploy failed its checks. The email says whether it rolled back. | [deploy-smoke.md](deploy-smoke.md) (#613) |
| A shop writes to support | Anything | `SUPPORT_EMAIL` |

## 2. Who is told

- **The owner** decides. Every SEV1 or SEV2 goes to the owner at once, by phone or text if email may be missed.
- **Engineering** (Claude, through a GitHub issue labelled `incident`) investigates and prepares the fix or rollback. Merges and deploys follow [AGENTS.md](../AGENTS.md) (Merging and deploying).
- **Shops** are told by the owner using the templates below: SEV1 within 1 hour, SEV2 the same day if they noticed.

| Severity | Examples | First response |
|---|---|---|
| SEV1 | Site down; `/readyz` failing; data lost or wrong; money wrong (payments, invoices, ledger); one shop sees another's data | Now, at any hour |
| SEV2 | One main task broken for many shops (sell, orders, staff, sign-in email) | Within 2 hours |
| SEV3 | Minor or one shop, with a workaround | Next working day |

**Cross-shop data exposure is always SEV1.** Take the affected page offline (roll back), keep the logs, and list which shops saw what before telling anyone.

## 3. First 15 minutes

1. Open a GitHub issue `Incident: <what> <UTC time>`, label `incident`, and write in it as you go. Never paste customer data, tokens or secrets.
2. Check:
   ```sh
   curl -sS https://aumkeeper.com/readyz         # "ok" means the app and Postgres are fine
   fly status -a aumkeeper-icy-smoke-5765
   fly logs -a aumkeeper-icy-smoke-5765          # search for the alert's request ID
   fly status -a aumkeeper-db
   fly releases -a aumkeeper-icy-smoke-5765 --image
   ```
3. Did it start right after a deploy? Then roll back (section 4) before debugging.
4. Is `/readyz` failing while `/healthz` is fine? Then the database is the problem: `fly status -a aumkeeper-db`, `fly logs -a aumkeeper-db`, and check the volume is not full with `fly volumes list -a aumkeeper-db`. The app keeps serving "unavailable" pages and reconnects on its own once Postgres answers.

## 4. Roll back the code

Follow [deploy-smoke.md](deploy-smoke.md), "Rolling back by hand" (find the last good image, deploy it, run the smoke check), then check `/readyz`.

- If the bad release **added a migration**, the older code must still work with the new schema. It should (rule 2 in [migrations.md](migrations.md)). Undo a schema change only by the steps in [migrations.md](migrations.md), "Rolling back".
- Do not merge to `main` until the fix is ready: a merge deploys.
- Then fix forward with a normal PR and CI green; an authorized agent holding the LOCK merges it after independent review (see [AGENTS.md](../AGENTS.md)).

## 5. Restore data

Only when data is lost or corrupted, never as a first step. Follow [database-recovery.md](database-recovery.md):

1. Stop the damage: roll back the code, or scale the app to 0 (`fly scale count 0 -a aumkeeper-icy-smoke-5765`) if writes are making it worse.
2. Restore into a new app, never over `aumkeeper-db`, compare totals, and decide with the owner whether to switch `DATABASE_URL` or copy only the lost rows back: the commands are in [database-recovery.md](database-recovery.md).
3. Anything entered after the snapshot (up to about a day) may be lost. List the affected shops and tell them exactly what to re-enter.

## 6. What to tell shops

Send from the support address. List owner emails with **Admin → Businesses → CSV** (`/admin/businesses.csv`). Be plain: what happened, what it means for them, what they should do, and when they will hear next.

**Outage (during):**
> Subject: AumKeeper is down right now
> AumKeeper has not been loading since about {time}. We are working on it and will email you again by {time}. Your saved data is safe. Until then, write sales down on paper and enter them when we are back.

**Resolved:**
> Subject: AumKeeper is working again
> AumKeeper was unavailable from {start} to {end} ({timezone}). Everything is working again. {Nothing you entered was lost. / Anything you entered between {start} and {end} did not save; please enter it again.} Sorry for the trouble. Reply to this email if anything looks wrong.

**Data problem:**
> Subject: A problem with your {invoices/stock/…} in AumKeeper
> On {date} a mistake on our side changed {what} for {date range}. We have {fixed it / restored it from our backup}. Please check {page} and reply if anything still looks wrong. {Anything you entered between {start} and {end} needs to be entered again.}

**Another business may have seen your data** (owner sends it, after confirming the facts):
> Subject: Important: a privacy problem affecting your AumKeeper account
> On {date} between {start} and {end}, a mistake in AumKeeper let {who} see {what data} from your business. We fixed it at {time}. {What we know about whether it was viewed.} We are sorry. Contact us at {support address} with any questions. {Any steps for them.}

## 7. Afterwards, within 2 days

In the incident issue, write: the timeline in UTC, the cause, how it was noticed (and how it could have been noticed sooner), what shops were told, and one or more follow-up issues so it cannot happen the same way again. Close the incident issue when the follow-ups exist.
