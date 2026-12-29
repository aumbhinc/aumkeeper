# Environment variables

Reference for every environment variable the code reads. Checked on 18 Dec 2026 by reading `os.Getenv`, the `getenv` parameters in `internal/config`, `internal/aispend`, `db` and `internal/pickupexpiry`, `cmd/deploycheck`, `fly.toml`, `fly.staging.toml` and the workflows. The "Read in" column gives one place; most variables are read in more than one. No values appear here, and none should be added.

The deployment files set only `BASE_URL` (`fly.toml`) and `APP_ENV` and `BASE_URL` (`fly.staging.toml`). Everything else is set as a Fly secret or in the environment. Longer explanations live in [assistant.md](assistant.md), [production-configuration.md](production-configuration.md), [staging.md](staging.md) and [development.md](development.md).

54 variables are read by the app or its deploy check, and 13 more by tests.

## Core

| Variable | Read in | What it does | Default or behaviour when unset | Secret |
|---|---|---|---|---|
| `APP_ENV` | `cmd/myapp/main.go:421` | `development` turns on development mode (dev mail log, fixed store-PIN key, relaxed headers); `staging` turns on the staging guards ([staging.md](staging.md)) | Production behaviour. Without `BASE_URL` outside development, sign-up emails are disabled (`main.go:244`) | no |
| `PORT` | `cmd/myapp/main.go:295` | Port the server listens on | `8080` | no |
| `BASE_URL` | `cmd/myapp/main.go:186` | Public origin used in emails and links, the Stripe webhook address and the alert subject | Sign-up emails are disabled outside development; card payments are not offered (`api/templates.go:18`) | no |
| `APP_TIMEZONE` | `internal/config/timezone.go:16` | IANA time zone that splits timesheet days and drives business-day logic | `America/Chicago`; an unknown name also falls back to it | no |
| `SUPPORT_EMAIL` | `api/templates.go:121` | Support address shown on public pages | Falls back to `SALES_EMAIL` | no |
| `SUPPORT_REPLY_TIME` | `api/templates.go:60` | Promised reply time shown with the support address, for example a phrase | The promise is left out | no |
| `SALES_EMAIL` | `cmd/myapp/main.go:1248` | Receives an email for each in-person plan order; also the fallback for `SUPPORT_EMAIL` and `FEEDBACK_EMAIL` | No order email; fallbacks resolve to empty | no |
| `ADMIN_EMAILS` | `cmd/myapp/main.go:1253` | Comma-separated sign-in emails of AumKeeper staff (platform admins): admin pages, customer stores, in-person order activation, pricing notice, feedback inbox; also the fallback for `ALERT_EMAILS`. The account needs no business. `/admin` shows how many addresses are set, never which. To change who is an administrator, follow [roles.md](roles.md#changing-the-platform-administrator) | Nobody is a platform admin | no |
| `FEEDBACK_EMAIL` | `cmd/myapp/main.go:403` | Inbox for in-app feedback | Falls back to `SALES_EMAIL` | no |
| `GOOGLE_ADS_TAG_ID` | `internal/adtag/adtag.go:23` | Google Ads tag id for public pages | No tag is loaded; a value that does not match the id pattern is treated as unset | no |
| `GOOGLE_ADS_SIGNUP_LABEL` | `internal/adtag/adtag.go:31` | Conversion label for sign-ups | No conversion is reported; a malformed value is treated as unset | no |

## Database

| Variable | Read in | What it does | Default or behaviour when unset | Secret |
|---|---|---|---|---|
| `DATABASE_URL` | `cmd/myapp/main.go:114` | Postgres connection string. Migrations run on it at start-up ([development.md](development.md)). On staging it must not name the production database ([staging.md](staging.md)) | The app starts with no-database routes only (`/healthz` answers, pages say unavailable). `internal/config/database.go:12` exits instead | yes (it holds a password) |
| `DB_MAX_CONNS` | `db/pool.go:39` | Maximum pool connections, 1 to 500; ignored when the URL sets `pool_max_conns`. Use 3 or more: with fewer, a one-step purchase that has an invoice number is refused (#1733) | `10`; an invalid value stops start-up | no |
| `DB_STATEMENT_TIMEOUT` | `db/pool.go:70` | Per-statement timeout as a duration such as `15s`; ignored when the URL sets `statement_timeout` | `15s`; `0` is accepted; an invalid value stops start-up | no |

## Mail

| Variable | Read in | What it does | Default or behaviour when unset | Secret |
|---|---|---|---|---|
| `SMTP_HOST` | `internal/mail/mailer.go:94` | SMTP server for all outgoing email | Development: email is printed to the log (`mailer.go:127`). Otherwise email is off | no |
| `SMTP_PORT` | `internal/mail/mailer.go:95` | SMTP port | `587` | no |
| `SMTP_USERNAME` | `internal/mail/mailer.go:112` | SMTP login name | Empty | no |
| `SMTP_PASSWORD` | `internal/mail/mailer.go:113` | SMTP password | Empty | yes |
| `MAIL_FROM` | `internal/mail/mailer.go:99` | From address; the display name is always set to AumKeeper | `AumKeeper <no-reply@aumkeeper.com>`; an invalid address turns email off | no |
| `MAIL_REDIRECT_TO` | `internal/mail/redirect.go:44` | Sends every email to this one inbox, with the real recipient in the subject and body. `off` disables the redirect | Development and staging redirect to a built-in default inbox (`redirect.go:13`); production does not redirect. Leave unset in production ([production-configuration.md](production-configuration.md)) | no |
| `STAGING_MAIL_ALLOW` | `internal/mail/mailer.go:84` | Addresses or `@domain` entries that get real email on staging | Nobody except the redirect inbox ([staging.md](staging.md)) | no |

## Assistant and Aum

| Variable | Read in | What it does | Default or behaviour when unset | Secret |
|---|---|---|---|---|
| `ANTHROPIC_API_KEY` | `internal/config/assistant.go:52` | Claude API key for every model call | Assistant, Aum and the website helper are off ([assistant.md](assistant.md)) | yes |
| `ASSISTANT_MODEL` | `internal/config/assistant.go:53` | Model for signed-in assistant calls | `claude-opus-5-5` (`DefaultAssistantModel`) | no |
| `PUBLIC_ASSISTANT_MODEL` | `internal/config/assistant.go:54` | Model for the website helper | `claude-opus-5-5` | no |
| `ASSISTANT_TIMEOUT` | `internal/config/assistant.go:64` | Per-call timeout, 2s to 60s | `20s`; an invalid or out-of-range value is replaced by it with a warning | no |
| `PUBLIC_ASSISTANT` | `api/templates.go:29` | `off` turns the public website helper off | On, when `ANTHROPIC_API_KEY` is set | no |
| `AUM_GUIDE` | `internal/render/renderer.go:2149` | `off` turns the field guide off | On, when `ANTHROPIC_API_KEY` is set | no |
| `TASK_TIMING` | `cmd/myapp/main.go` (`handlers.NewTaskTimingHandler`) | `on` turns on consented task timing at `/measure` for usability sessions (Operation Aum Direct S0, #1224). Staging only | Off: `/measure` answers 404 | no |
| `AUM_DIRECT` | `api/handlers/storefront.go` (`DirectEditEnabled`) | `on` offers Edit Mode on the owner's own storefront (Operation Aum Direct, #1225). Keep off in production until Edit Mode can change something (#1226) | Off | no |
| `AI_SPEND_KILL` | `internal/aispend/aispend.go:158` | `1` stops every model call at once | Calls allowed within the caps | no |
| `AI_PRICES` | `internal/aispend/aispend.go:196` | Model prices in cents per million tokens, `model=in:out,prefix*=in:out` | A high built-in fallback price ([assistant.md](assistant.md), AI spending caps). A malformed value stops start-up | no |
| `AI_PLATFORM_DAILY_CAP_CENTS` | `internal/aispend/aispend.go:179` | Whole-platform spend cap per UTC day, in cents | `5000` | no |
| `AI_PUBLIC_DAILY_CAP_CENTS` | `internal/aispend/aispend.go:182` | Website helper cap per UTC day, in cents | `300` | no |
| `AI_FREE_MONTHLY_CAP_CENTS` | `internal/aispend/aispend.go:186` | Per-business monthly cap on Free | `50` | no |
| `AI_INTELLIGENT_MONTHLY_CAP_CENTS` | `internal/aispend/aispend.go:187` | Per-business monthly cap on Intelligent | `1500` | no |
| `AI_SPECIALIST_MONTHLY_CAP_CENTS` | `internal/aispend/aispend.go:188` | Per-business monthly cap on Specialist | `15000` | no |

## Storefront

| Variable | Read in | What it does | Default or behaviour when unset | Secret |
|---|---|---|---|---|
| `STOREFRONT_BASE_DOMAIN` | `cmd/myapp/main.go:422` | AumKeeper-controlled domain for `<slug>.<domain>` shop hosts ([commerce-release-scope.md](commerce-release-scope.md)) | Shops are served only under `/shop/<slug>` on `BASE_URL` | no |
| `OFFER_COUNTRIES` | `cmd/myapp/main.go` | Countries owners on this server can choose before they are offered everywhere, such as `NP` ([currency.md](currency.md)). For staging; leave it unset in production | Only countries marked `Offered` in `internal/currency` | no |
| `STOREFRONT_ORDERS_ENABLED` | `cmd/myapp/main.go:455` | `true` registers `POST /shop/{slug}/cart/checkout` so guests can place pickup orders | Checkout stays a read-only preview | no |
| `CHECKOUT_SIGNING_KEY` | `cmd/myapp/main.go:454` | Key that signs checkout quotes; at least 32 bytes is required for orders to be on | Orders are off even if `STOREFRONT_ORDERS_ENABLED=true` | yes |
| `STORE_PIN_KEY` | `cmd/myapp/main.go:1324` | HMAC key for store-device staff PINs; 32 or more characters | PINs are off (a fixed built-in key is used in development only) | yes |
| `PICKUP_UNATTENDED_MINUTES` | `internal/domain/pickup_unattended.go:32` | Minutes a new pickup order may wait before it counts as unattended, 1 to 1440 | `10`; an invalid value also gives `10` | no |
| `PICKUP_EXPIRY_DISABLED` | `internal/pickupexpiry/pickupexpiry.go:26` | `true` turns off automatic cancelling of unaccepted pickup orders; restart to apply ([production-configuration.md](production-configuration.md)) | Worker runs | no |
| `ROUTINES_DISABLED` | `cmd/myapp/main.go` | `true` stops the worker that makes routine rounds and emails late critical ones; restart to apply ([routines.md](routines.md)) | Worker runs | no |

## Billing

| Variable | Read in | What it does | Default or behaviour when unset | Secret |
|---|---|---|---|---|
| `STRIPE_SECRET_KEY` | `cmd/myapp/main.go:1227` | Stripe API key. On staging only test keys are accepted | Checkout is disabled (`main.go:1240`). Stays unset until the founder authorizes billing ([production-configuration.md](production-configuration.md)) | yes |
| `STRIPE_PRICE_ID` | `cmd/myapp/main.go:1219` | Stripe recurring price for the Intelligent plan | Checkout is disabled | no |
| `STRIPE_SPECIALIST_PRICE_ID` | `cmd/myapp/main.go:1220` | Stripe recurring weekly price for Specialist, charged per location | No Specialist card checkout. Specialist is not orderable at all while `SpecialistComingSoon` is true (`internal/domain/subscription.go:237`) | no |
| `STRIPE_WEBHOOK_SECRET` | `cmd/myapp/main.go:1221` | Signing secret for `<BASE_URL>/stripe/webhook` | Payments do not activate workspaces (`main.go:1245`) | yes |

## Custom domains

| Variable | Read in | What it does | Default or behaviour when unset | Secret |
|---|---|---|---|---|
| `CUSTOM_DOMAINS_ENABLED` | `cmd/myapp/custom_domains.go:20` | `true` turns on shop owners' own domains ([custom-domains.md](custom-domains.md)) | Off | no |
| `CUSTOM_DOMAIN_CNAME_TARGET` | `cmd/myapp/custom_domains.go:36` | DNS name owners point a CNAME at | `<FLY_APP_NAME>.fly.dev` for the checker; empty on the settings page (`main.go:690`) | no |
| `CUSTOM_DOMAIN_IPV4` | `cmd/myapp/main.go:691` | IPv4 address shown for A records; also an A address the checker accepts (`custom_domains.go:41-45`) | Empty | no |
| `CUSTOM_DOMAIN_IPV6` | `cmd/myapp/main.go:692` | IPv6 address shown for AAAA records; also an AAAA address the checker accepts (`custom_domains.go:41-45`) | Empty | no |
| `FLY_APP_NAME` | `cmd/myapp/custom_domains.go:35` | Fly app name, set by Fly on each machine; used for certificates | Domain checks are off without it and `FLY_API_TOKEN` (`custom_domains.go:32`) | no |
| `FLY_API_TOKEN` | `cmd/myapp/custom_domains.go:58` | App-scoped Fly token used to request and delete certificates; set with `fly secrets set` (#1060). The GitHub Actions deploy token has the same name but is a separate secret; keep them different tokens | Domain checks are off | yes |

## Operations

| Variable | Read in | What it does | Default or behaviour when unset | Secret |
|---|---|---|---|---|
| `ALERT_EMAILS` | `cmd/myapp/main.go:54` | Recipients of error alert email ([monitoring.md](monitoring.md)) | Falls back to `ADMIN_EMAILS`; with neither, alerts are log-only | no |
| `ACCOUNTANT_EXPORT_DISABLED` | `cmd/myapp/main.go:1053` | `true` turns the accountant CSV export off | Export on | no |
| `SMOKE_SESSION` | `cmd/deploycheck/main.go:89` | Session cookie of the smoke account for the signed-in deploy check ([deploy-smoke.md](deploy-smoke.md)). Read by `cmd/deploycheck`, not by the app | The signed-in check is reported unverified | yes |
| `SMOKE_ADMIN_SESSION` | `cmd/deploycheck/main.go:90` | Session cookie of the admin smoke account. Read by `cmd/deploycheck` | The staff-page check is reported unverified | yes |

## Tests only

| Variable | Read in | What it does | Default or behaviour when unset | Secret |
|---|---|---|---|---|
| `TEST_DATABASE_URL` | `db/migrate_test.go:16` | Disposable Postgres for tests ([development.md](development.md)) | Database tests skip | yes (holds a password) |
| `PERF` | `cmd/myapp/perf_test.go:42` | `1` runs the performance gate | Skipped | no |
| `SCREENSHOT_DIR` | `cmd/myapp/screenshots_test.go:142` | Output folder for the screenshot test ([screenshots.md](screenshots.md)) | Skipped | no |
| `CHROME_PATH` | `cmd/myapp/assistant_browser_test.go:49` | Chrome binary for browser tests | Looks for common names | no |
| `CI` | `cmd/myapp/assistant_browser_test.go:115` | Set by CI; makes missing Chrome or database a failure instead of a skip | Missing Chrome skips | no |
| `ACTION_COVERAGE_DUMP` | `internal/assistant/action_coverage_test.go:90` | Non-empty prints the routes and actions the coverage test discovered | Not printed | no |
| `ACTION_COVERAGE_SKELETON` | `internal/assistant/action_coverage_test.go:93` | File path to write a coverage skeleton to | Not written | no |
| `ASSISTANT_SHOT_DIR` | `cmd/myapp/assistant_browser_test.go:151` | Folder for screenshots from the assistant browser test | No screenshots | no |
| `AUM_SHOT_DIR` | `cmd/myapp/aum_fab_browser_test.go:69` | Folder for screenshots from the Aum button browser test | No screenshots | no |
| `INLINE_REVIEW_SHOT_DIR` | `cmd/myapp/inline_review_browser_test.go:111` | Folder for screenshots from the inline review browser test | No screenshots | no |
| `JOURNEY_SHOT_DIR` | `cmd/myapp/signup_journey_browser_test.go:81` | Folder for screenshots from the sign-up journey browser test | No screenshots | no |
| `GITHUB_SHA` | `cmd/myapp/screenshots_test.go:103` | Set by GitHub Actions; the commit recorded with screenshots | Recorded as `local` | no |
| `GITHUB_STEP_SUMMARY` | `cmd/myapp/golden_path_test.go:235` | Set by GitHub Actions; the golden path and performance timings are also written to the job summary (`perf_test.go:170`) | Timings go only to the test log | no |

## Named elsewhere but not read by any code

- `SSN_ENCRYPTION_KEY`: listed in `.env.example:55`, [production-configuration.md](production-configuration.md) and [staging.md](staging.md). No Go, SQL, YAML or TOML file reads it. It is retired in the application.
- `OPERATOR_PASSWORD`: named in [database-recovery.md](database-recovery.md) as a Fly Postgres setting. This repository does not read it.
- `STAGING_ENABLED`: a GitHub repository variable read by `.github/workflows/ci.yml`, not an environment variable of the app.
- GitHub Actions secrets used by the workflows and not by the app: `FLY_API_TOKEN` (the deploy token; the app's own `FLY_API_TOKEN`, under Custom domains, is a separate Fly secret with the same name), `STAGING_FLY_API_TOKEN`, `FLY_RESTORE_DRILL_TOKEN`, `STAGING_SMOKE_SESSION`, `STAGING_SMOKE_ADMIN_SESSION`. The workflows also pass `ALERT_EMAILS`, `SMTP_*`, `MAIL_FROM`, `SMOKE_SESSION` and `SMOKE_ADMIN_SESSION` from secrets of the same names.
- `POSTGRES_PASSWORD` and `POSTGRES_DB`: set on the CI Postgres service container, not read by the app.

## Not established from the repository

- Which of these are set in production or staging, and their values. That is production state; see [production-configuration.md](production-configuration.md).
