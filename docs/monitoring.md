# Monitoring and alerts

Tracking: #45.

## What the app does itself

- **Error emails.** Every panic and every 5xx response is logged and emailed to `ALERT_EMAILS` (comma-separated), or to `ADMIN_EMAILS` if that is unset. Email goes through the same SMTP settings as sign-in links (`SMTP_HOST`, etc.).
  - Panics are recovered: the visitor gets a 500 page and the email includes the stack trace.
  - `/healthz` and `/readyz` never send error emails; the uptime monitor alerts for those.
  - Paths are grouped (`/orders/12` → `/orders/{n}`). The same problem is emailed at most once per 10 minutes, and the next email says how many repeats were skipped. At most 10 alert emails go out per hour per machine.
- **Health endpoints.**
  - `/healthz`: the process is up. Fly checks it every 30 seconds and restarts a machine that stops answering. It never touches the database.
  - `/readyz`: the app is up **and** Postgres answers within 3 seconds. Returns 503 otherwise. Use this for the outside uptime monitor.

## Setup (owner)

1. Set alert recipients: `fly secrets set ALERT_EMAILS=you@example.com`
2. Make sure SMTP is configured (it already is if sign-in emails work).
3. Send a test alert after deploying:

   ```sh
   fly ssh console -C "/app/run-app alert-test"
   ```

   It prints `✅ Test alert sent` or the reason it failed. Check the inbox and spam folder.
4. Add an outside uptime monitor, so you hear about outages even when the app cannot send email (for example Better Stack, UptimeRobot or Fly's own checks with notifications):
   - `https://aumkeeper.com/readyz`, every 1 minute, alert after 2 failures, by email and SMS
   - `https://aumkeeper.com/`, every 5 minutes
5. Trigger one real alert on purpose to finish #45: use an isolated staging app with an invalid database connection for the readiness alert, and separately test the application alert email. Health endpoints intentionally suppress application error emails. Do not stop the production database for this test.

## Independent GitHub probe

The Production uptime workflow checks the homepage, liveness and readiness. It is scheduled every 10 minutes (`.github/workflows/uptime.yml`), but GitHub runs scheduled workflows best effort: it ran 19 times from 9 to 18 Dec 2026 (about twice a day; Actions run history). It can be dispatched manually. Failed probes fail the workflow. Configure and verify GitHub failure notifications; this is a supplemental check, not a guaranteed alerting SLA or replacement for a dedicated one-minute monitor. Record a successful manual run and a controlled staging alert test before closing #45.

When the probe fails after passing before, the same run investigates it as a regression and files one deduplicated issue: see [docs/regression.md](regression.md).

## When an alert fires

Follow [docs/incident-playbook.md](incident-playbook.md). The monthly alert test and error review are in [docs/operations-routine.md](operations-routine.md).

## After each deploy

The deploy job smoke-checks production and rolls back automatically when it can, then emails `ALERT_EMAILS` on failure. See [docs/deploy-smoke.md](deploy-smoke.md).
