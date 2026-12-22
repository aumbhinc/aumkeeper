# Smoke check and automatic rollback after a deploy

Tracking: #613. Workflow: `.github/workflows/deploy-fly.yml`, called by `CI / Deploy` on every merge to `main`.
Checker: `cmd/deploycheck` (logic in `internal/smoke`).

## What happens on every production deploy

1. **Record the live release.** `flyctl releases --json` gives the newest completed release. Its image is what a rollback goes back to. If that release is already a newer commit than this run's, nothing is deployed and the job ends green with a warning (see [Deploys never go backwards](#deploys-never-go-backwards)).
2. **Check the smoke session on the live release.** If `SMOKE_SESSION` is set, the dashboard is opened with it before deploying. If the live release does not accept it (for example because it expired), the signed-in checks are reported UNVERIFIED for this deploy, not passed, and the run shows a warning. An expired secret never rolls back a good deploy.
3. **Deploy.** `flyctl deploy --image-label git-<commit>`. The label records the commit in the image name, so the next deploy knows which commit is live. The health probe from #607 still counts failed requests during the deploy.
4. **Smoke check.** `deploycheck smoke` loads these pages, trying each up to 3 times, 5 seconds apart:

   | Check | Request | Passes when |
   |---|---|---|
   | Readiness | `GET /readyz` | 200 `ok`: the app is up and Postgres answers |
   | Home page | `GET /` | 200 and the page renders |
   | Sign-in form | `GET /` | the passwordless sign-in form (`action="/auth/start"`) is on the page |
   | Features page | `GET /features/orders` | 200 |
   | Unknown store | `GET /shop/admin` (a reserved address no store can have) | 404, never a store page or an error |
   | Live store (optional) | `GET /shop/<SMOKE_STORE_SLUG>` signed out; production reads the repository variable `SMOKE_STORE_SLUG`, staging `STAGING_SMOKE_STORE_SLUG` | 200 with the store page's marker, `data-aum-store="<slug>"` on its main element, which renders whatever sections the owner hides in Store Studio and never on the not-found page. A release that breaks public stores is rolled back. The store is first checked on the live release: if it doesn't pass there, the check is skipped for that deploy with a warning that points to that step's log, so an owner's action never rolls back a good release. An owner can also hide the store while a deploy runs, so a 404 after the deploy is reported UNVERIFIED with a warning and needs a person to open the store; any other failure (an error page, a page without the store) rolls back. Without the variable, or when skipped, it is reported UNVERIFIED (#1198) |
   | Signed-in page | `GET /dashboard` with the smoke account's session | 200 with the Sign out button, not a redirect to sign in |
   | Merchant kept out of staff pages | `GET /admin/prospects` with the same smoke account's session | 404. A 200 means the merchant account is staff, or staff pages opened to everyone, and fails the check |
   | Signed-in staff page | `GET /admin/prospects` with the admin smoke account's session (`SMOKE_ADMIN_SESSION`, optional) | 200 with "Unclaimed businesses". A signed-in account that is not in `ADMIN_EMAILS` gets a 404 and fails the check |

   The checks only read. They never submit the sign-in form, so a deploy sends no email. Redirects are not followed, so the session cookie goes only to `https://aumkeeper.com`. The output never prints the session.
5. **Roll back if the deploy or the smoke check failed.** This happens automatically only when all of these are true:
   - the live release's image was recorded in step 1;
   - that image carries a `git-<commit>` label;
   - the deploy added no file under `db/migrations/*.up.sql` since that commit.

   The rollback runs `flyctl deploy --image <previous image>` and repeats the smoke check. If a migration was added, the code is **not** rolled back automatically: the migration has already run, and the older code may not work with the new schema. A person then decides using [docs/migrations.md](migrations.md), "Rolling back".
6. **Alert.** On any failure, the job emails `ALERT_EMAILS` with what failed, whether it rolled back, and the smoke output. It then fails, so the run shows red and GitHub's own failed-workflow email goes out too.

The first deploy after this workflow ships has no labelled live image, so that one deploy is checked but not rolled back automatically. Every deploy after it can be.

## Deploys never go backwards

Tracking: #778. Deploy jobs start in the order their tests finish, not in commit order. Two rules keep production from ending on an older commit when merges land close together.

1. **Deploys for one environment run one at a time, and a newer one no longer cancels the one waiting.** The job's concurrency group uses `queue: max`, so every deploy waits its turn. GitHub lets up to 100 wait and cancels any beyond that. Before, a newly waiting deploy cancelled the one already waiting, and that could be the newest commit's.
2. **An older commit never replaces a newer one.** Before deploying to production, the job compares its commit with the live release's commit. If the live release already includes it, the session check and the deploy are skipped and the job ends green with a warning: "Production already runs ... Nothing was deployed."

Together: whatever order the jobs run in, an older commit does not end up over a newer one, and the newest commit whose tests passed gets its deploy. If that deploy fails its smoke check it is rolled back as described above. A deploy that was skipped by rule 2 is not a failure.

Limits of rule 2. When the comparison cannot be made, the job deploys as it did before the rule existed:
- the live image has no full `git-<commit>` label (for example an image deployed by hand);
- the two commits are more than 300 commits apart;
- the live commit cannot be fetched.

A re-run of the live commit's own run deploys it again. Rule 2 applies to production only; a staging deploy by hand may go back on purpose.

The cost: when several merges land together, each one's deploy job still runs in turn. In the worst order every commit is deployed, one after another, before the newest is live.

To put an older release back on purpose, use [Rolling back by hand](#rolling-back-by-hand). Re-running an older commit's run does not do it.

Both rules live in the workflow file, and a re-run uses the workflow file of its own commit. A run created before this change (#778) has neither rule, so do not re-run one of those: it can still deploy its older commit over a newer one.

## Owner setup (one time)

These steps need the owner's accounts. Until they are done, the workflow still runs the public checks and the rollback, and lists the checks it cannot run as UNVERIFIED (never PASS), with a warning and a NOT VERIFIED line in the run summary.

1. **Smoke account (signed-in check).**
   1. In a private browser window, sign up on https://aumkeeper.com with a mailbox only you use for this, for example `smoke@<your domain>`. Create a workspace named `AumKeeper smoke check`. Do not add real data.
   2. In that window, open the browser's developer tools, then Application (or Storage), then Cookies, and copy the value of `aumkeeper_session`.
   3. Close the window **without signing out**. Signing out ends the session.
   4. Save it: `gh secret set SMOKE_SESSION --repo aumbhinc/aumkeeper` and paste the value.

   A session lasts 90 days without use and every deploy uses it, so it normally stays valid. If a run warns that the live release did not accept `SMOKE_SESSION`, repeat steps 1.1 to 1.4, signing in to the same account. The check only reads `/dashboard`, which still works after the trial ends.
   **Admin smoke account (optional, staff page check).** Repeat steps 1.1 to 1.3 with a second mailbox used only for this, for example `smoke-admin@<your domain>`, and add that address to the app's `ADMIN_EMAILS` Fly secret. Save its cookie with `gh secret set SMOKE_ADMIN_SESSION --repo aumbhinc/aumkeeper`. This account can open every staff page, so keep the mailbox private and renew or delete the secret when someone leaves. The deploy check only reads `/admin/prospects`; the *New store verification* workflow also uses this secret to read `/admin/stores/live.json` (live store addresses and last change, no owner details) and emails its results to `ALERT_EMAILS`; because the repository is public, it never writes a store address to an issue, its log or its cache (#1198). The smoke account in step 1 must be an ordinary merchant, not in `ADMIN_EMAILS`, and the two secrets must hold sessions of different accounts: deploycheck refuses the same session in both. Without the secret, the check is reported UNVERIFIED. If the live release rejects either session before a deploy, both signed-in checks are reported UNVERIFIED for that deploy, as for `SMOKE_SESSION`.

2. **Alert email.** Add these repository secrets with the same values as the Fly secrets the app already uses (`fly secrets list` shows the names):
   `ALERT_EMAILS`, `SMTP_HOST`, `SMTP_PORT`, `SMTP_USERNAME`, `SMTP_PASSWORD`, `MAIL_FROM`.
   Without them, the job still fails and GitHub emails you, but `ALERT_EMAILS` gets nothing.
3. **Rehearse a rollback on staging.** Follow [staging.md](staging.md), Owner setup step 9. The workflow refuses `drill` for production. #47 covers the production rehearsal.

## Rolling back by hand

Run these from the repository root, so `flyctl` uses the app in `fly.toml`.

```sh
flyctl releases --image          # find the last good release's image
flyctl deploy --image registry.fly.io/aumkeeper-icy-smoke-5765:git-<commit>
go run ./cmd/deploycheck smoke -base https://aumkeeper.com
```

Set `SMOKE_SESSION` in your shell to include the signed-in check. If the bad release added a migration, read [docs/migrations.md](migrations.md) first.

## Running the smoke check yourself

```sh
go run ./cmd/deploycheck smoke -base https://aumkeeper.com
```

Exit codes: 0 all passed; 1 a check failed; 2 bad flags; 3 only the session was rejected.

## Checking a customer's store (#1198)

The deploy smoke check proves the app works. Before telling an owner or the founder that **a store** is live, also check it as a signed-out customer:

```sh
scripts/storefront-acceptance.sh https://aumkeeper.com <shop-slug> [another-shop-slug]
```

GET requests only, so it is safe on a real customer's store. It checks the store page, visible products, product links, quote forms, whether anything can be ordered, a 404 for an unknown store, and with a second shop that this store's products aren't served under it. A SKIP is a feature not deployed or not applicable, never a pass.

Steps that submit something are done by a person on a phone, **on staging** ([staging.md](staging.md)), or on a real store only with its owner's approval: publish, share, send a quote request or test order, see it once in the owner's inbox, hear the owner's alert on an open tab (phones don't play sound in the background; say so), and note the time. Record the outcome on the customer's issue, without contact details.

