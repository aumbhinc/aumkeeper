# Staging

Tracking: #612, #613, #1059. Config: `fly.staging.toml`. Region: staging and its database run in **`sjc` (San Jose)**; production stays in `dfw`. The deploy workflows pass `region: sjc` for staging, and `db/staging_region_workflow_test.go` fails if any of them drift apart. Deploys: the `staging` job in `.github/workflows/ci.yml` and the manual `Staging deploy` workflow (`.github/workflows/staging.yml`), both through `.github/workflows/deploy-fly.yml`.

## The flow on every merge to `main`

1. **Build & test** runs as before.
2. **Deploy to staging.** The same code is deployed to the staging app. Migrations run on the staging database at startup, exactly as they do in production. Then the smoke check runs, with a rollback on failure ([docs/deploy-smoke.md](deploy-smoke.md)).
3. **Deploy to Fly (production)** runs only if staging passed. If staging fails, production is not touched and the alert email says so.

Until the owner sets the repository variable `STAGING_ENABLED` to `true`, the staging job is skipped and production deploys as before. So merging this config changes nothing until staging exists.

Production builds its own image from the same commit. It does not reuse the staging image.

## What keeps staging away from real data, email and money

The app turns these guards on when `APP_ENV=staging` (set in `fly.staging.toml`):

| Guard | Behaviour | Test |
|---|---|---|
| Database | The app refuses to start if `DATABASE_URL` names the production database app (`aumkeeper-db`, in any form such as `.flycast` or `.internal`), or if neither its host nor its database name contains `staging`. | `internal/config/staging_test.go` |
| Email | Every message is redirected to `aumkeeper@gmail.com` (or `MAIL_REDIRECT_TO`), with the original recipient in the subject and body, so no customer is emailed. Only that inbox and recipients in `STAGING_MAIL_ALLOW` (comma-separated addresses, or `@domain` for a whole domain) get real email. Every other message, sign-in links included, is written to the staging log and not sent. Without `SMTP_HOST` nothing is sent at all. | `internal/mail/staging_test.go`, `internal/mail/redirect_test.go` |
| Payments | Only Stripe test-mode keys (`sk_test_…`) are accepted. With a live key, checkout stays off. | `cmd/myapp/staging_test.go` |

Staging has no SMS or other outbound channels. The assistant (`ANTHROPIC_API_KEY`) is off unless you set a key on staging.

**Never** restore a production backup into staging, attach the production database to it, or copy production secrets to it. Staging holds test shops only.

## Turning AI on in staging (#1103)

Only the founder does this. The key goes from the Claude Console to Fly and nowhere else: never into GitHub (issues, files or Actions), a chat, a screenshot or a log.

1. **Make a key that can do little harm.** In the [Claude Console](https://platform.claude.com/settings/workspaces) create a workspace named `aumkeeper-staging`. On its **Spend limits** tab set a low monthly limit, such as $20, and an alert. Create one key inside that workspace. Never use production's key.
2. **Hand it to staging without leaving a copy.** In a terminal signed in to Fly, paste this **one line** and press Enter. **Only when it says `Staging key:`**, paste the key and press Enter. Nothing is shown, and the key is in neither the command history nor the process list:
   ```sh
   K=; until [ -n "$K" ]; do printf 'Staging key: '; read -rs K; echo; done; printf 'ANTHROPIC_API_KEY=%s\n' "$K" | fly secrets import -a aumkeeper-staging; unset K
   ```
   If the key ever shows on the screen, disable it in the Console and start again.
   Check that the command says `aumkeeper-staging`, never `aumkeeper`. The staging app restarts by itself.
3. **Lower the app's own limits too**, and give it the model's real price from Anthropic's pricing page, in cents per million tokens (input:output). Without a price the app counts a deliberately high one:
   ```sh
   fly secrets set -a aumkeeper-staging AI_PLATFORM_DAILY_CAP_CENTS=500 AI_PRICES='<model>=<in>:<out>'
   ```
4. **Check.** `fly secrets list -a aumkeeper-staging` shows the name and a digest, never the key. https://aumkeeper-staging.fly.dev/readyz says `ok`. Ask Aum answers on a test shop.
5. **Test with made-up shops only.** What a menu reading cost is on `/admin/ai-economics`.

**To stop:** `fly secrets set -a aumkeeper-staging AI_SPEND_KILL=1` stops every call. If the key may have been seen by anyone, disable it in the Console first, then make a new one.

**To measure menu reading** before #1103 is on staging, run `cmd/menueval` on your own computer (Go needed), giving it the same key in the same way, as one line:
```sh
K=; until [ -n "$K" ]; do printf 'Staging key: '; read -rs K; echo; done; ANTHROPIC_API_KEY="$K" go run ./cmd/menueval cmd/menueval/testdata/*.json; unset K
```
It prints products and prices right, seconds and cost for each menu, and nothing about the key.

## Owner setup (one time)

These steps need your Fly and GitHub accounts. Nothing here touches production. `scripts/staging-setup.sh` does steps 1 to 4 and keeps anything that already exists (app, database, secrets), so it is safe to run again. It never sets `STAGING_ENABLED`.

1. **Create the app.** `fly apps create aumkeeper-staging --org personal`. If the name is taken, choose another and change `app` and `BASE_URL` in `fly.staging.toml` and `base-url` in `ci.yml` and `staging.yml`.
2. **Create its own database.** Its name must contain `staging`:
   ```sh
   fly postgres create --name aumkeeper-staging-db --org personal --region sjc \
     --initial-cluster-size 1 --vm-size shared-cpu-1x --volume-size 1
   fly postgres attach aumkeeper-staging-db -a aumkeeper-staging
   ```
   `attach` sets `DATABASE_URL` on the staging app only. Check it with `fly secrets list -a aumkeeper-staging`: the host must be `aumkeeper-staging-db…`, never `aumkeeper-db`.
3. **Secrets for the staging app** (`fly secrets set -a aumkeeper-staging …`):
   - `STAGING_MAIL_ALLOW=you@yourdomain.com` (plus any tester addresses, or `@yourdomain.com`)
   - Optional, for real email to those addresses and for the staging alert test in #45: `SMTP_HOST`, `SMTP_PORT`, `SMTP_USERNAME`, `SMTP_PASSWORD`, `MAIL_FROM`, `ALERT_EMAILS`. A sandbox SMTP service such as Mailtrap is fine.
   - Optional: Stripe **test-mode** keys only (`STRIPE_SECRET_KEY=sk_test_…`, a test `STRIPE_PRICE_ID` and a test webhook secret).
   - Do not set production's `CHECKOUT_SIGNING_KEY` or Stripe live keys. `SSN_ENCRYPTION_KEY` is retired and no code reads it (see [production-configuration.md](production-configuration.md)); do not copy it either.
   - For a test order on staging: `STOREFRONT_ORDERS_ENABLED=true` and a staging-only `CHECKOUT_SIGNING_KEY="$(openssl rand -hex 32)"`.
4. **Deploy token for GitHub.** `fly tokens create deploy -a aumkeeper-staging -x 720h | gh secret set STAGING_FLY_API_TOKEN -R aumbhinc/aumkeeper` (the token goes through standard input, never the command line). A deploy token for one app cannot touch production. It expires after 30 days: replace it the same way.
5. **First deploy by hand**, from Actions, then `Staging deploy (manual)`, then Run workflow with drill off (or `gh workflow run staging.yml -R aumbhinc/aumkeeper -f drill=false`). This works with `STAGING_ENABLED` unset. Then open https://aumkeeper-staging.fly.dev/readyz, which should show `ok`. A staging app only starts if the database guard passes, so `ok` also proves `DATABASE_URL` is not production's.
6. **Test shops.** Sign up on staging with an allowed address, or read the sign-in link with `fly logs -a aumkeeper-staging`. Create one or two shops with made-up products and customers.
7. **Smoke account.** Sign up a staging smoke account and save its `aumkeeper_session` cookie as `STAGING_SMOKE_SESSION`, the same way as production's (see [docs/deploy-smoke.md](deploy-smoke.md), Owner setup step 1).
8. **Turn on promotion, only with founder approval** and after steps 5 to 7 and 9 have passed. Set the repository variable `STAGING_ENABLED=true` (Settings, then Secrets and variables, then Actions, then Variables). From then on every merge goes to staging first.
9. **Rehearse a rollback** for #613: run `Staging deploy (manual)` with drill on. The smoke check fails on purpose, staging rolls back to the previous release, the smoke check passes again and `ALERT_EMAILS` gets the email. Link the run in #613.
