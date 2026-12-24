# Local development

Checked against the repository on 18 Dec 2026. Anything not in the repository is marked "not established from the repository".

## Requirements

- Go 1.26.12, as `go.mod` says. CI installs it from `go.mod` (`go-version-file`).
- PostgreSQL. CI runs the `postgres:18` image (`.github/workflows/ci.yml`), and production runs Postgres 18 ([database-recovery.md](database-recovery.md)).
- Chrome or Chromium, only for the browser tests (see "Tests that skip").
- `tesseract` on the path, only if you want the practice-photo reading in `api/handlers/ask_practice.go:82` to work. The production image installs it (`Dockerfile`). Whether any test needs it is not established from the repository.
- Docker is not mentioned anywhere in the repository. The command below is one way to get the same database CI uses; any Postgres you can discard works.

## Building in an agent sandbox

Some agent sessions can't reach `proxy.golang.org`, so `go` fails at "downloading go1.26.12" and at `go mod download`.
- **Toolchain:** the same build `actions/setup-go` uses can be downloaded from GitHub. Unpack it and run with `GOTOOLCHAIN=local`:
  `curl -sL "$(curl -s https://raw.githubusercontent.com/actions/go-versions/main/versions-manifest.json | python3 -c "import json,sys;print(next(f['download_url'] for v in json.load(sys.stdin) if v['version']=='1.26.12' for f in v['files'] if f['platform']=='linux' and f['arch']=='x64'))")" | (mkdir -p /opt/go126 && tar -xz -C /opt/go126)`
- **Modules:** `scripts/sandbox-go-modules --apply`, from the repository root. Several dependencies are served only from golang.org, gopkg.in, go.yaml.in and go.opentelemetry.io, which a sandbox may not reach, but all of them are published from GitHub. The script fetches each version in `go.sum` from its own GitHub repository, packs it with Go's module-zip code, and points `go` at that folder. `go` still checks every file against `go.sum`, so a wrong archive is refused, never used. Measured on 24 Dec 2026 on 2 cores: about 5 minutes to build the mirror, then `go build ./...` in 75 seconds. After that `go build`, `go vet` and the tests run locally. Undo with `go env -u GOPROXY GOSUMDB`.
  - It needs `codeload.github.com` to be reachable. Where it isn't, CI is the build and test environment (founder authorization, 15 Dec 2026). `gofmt` works without modules.
  - `govulncheck` and `staticcheck` (the *Quality gates* workflow) are not in `go.sum`, so those two stay with CI.
  - Never add a dependency from a sandbox built this way. `go` checks what is in `go.sum`, but with `GOSUMDB=off` a module that isn't there would be accepted unchecked. The mirror holds only what `go.sum` names, so `go get`, `go mod tidy` and `go mod download all` don't work with it anyway.
  - `go env -w` is `go`'s per-user setting, and a `GOPROXY` environment variable overrides it; the script says so if that happens.
- **Postgres:** the sandbox has PostgreSQL 16 (`/usr/lib/postgresql/16/bin`), CI has 18. Start a throwaway cluster as the `postgres` user with `initdb` and `pg_ctl`; a migration that needs a newer server than 16 is reported as a sandbox limit, not a defect. For example:
  ```sh
  mkdir -p /tmp/pg && chown postgres /tmp/pg
  su postgres -c "/usr/lib/postgresql/16/bin/initdb -D /tmp/pg/data -U postgres --auth=trust"
  su postgres -c "/usr/lib/postgresql/16/bin/pg_ctl -D /tmp/pg/data -o '-c fsync=off -c unix_socket_directories=/tmp' -l /tmp/pg/log start"
  psql -h localhost -U postgres -c "ALTER USER postgres PASSWORD 'postgres'" -c "CREATE DATABASE aumkeeper_test"
  export TEST_DATABASE_URL='postgres://postgres:postgres@localhost:5432/aumkeeper_test?sslmode=disable'
  ```
  On 24 Dec 2026 all 143 migrations applied on 16, and every package except `cmd/myapp` passed in under 4 minutes. `cmd/myapp` was not run as a whole there: it takes more than 10 minutes, and CI runs it in two shards. Agents working side by side each need their own database: the tests create and drop schemas.

## A disposable Postgres

CI starts a Postgres service with user `postgres`, password `postgres`, database `aumkeeper_test` and port 5432. A local equivalent:

```sh
docker run --rm -d --name aumkeeper-test-db -p 5432:5432 \
  -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=aumkeeper_test postgres:18
export TEST_DATABASE_URL='postgres://postgres:postgres@localhost:5432/aumkeeper_test?sslmode=disable'
```

Use a database you can throw away. Tests apply every migration to it and several create and drop their own schemas (`db/entitlement_backfill_test.go:28`, `cmd/myapp/timeclock_test.go:164`). Never point `TEST_DATABASE_URL` at staging or production.

## How migrations are applied

- The app embeds every `db/migrations/*.up.sql` file (`db/migrate.go:16`). The `.down.sql` files are not embedded and are run by hand only.
- At start-up, once `DATABASE_URL` is set, the app pings Postgres and calls `db.Migrate`, retrying with backoff until both succeed (`cmd/myapp/main.go`, the `retryUntil` block after the pool is created). Files run in name order, each in its own transaction, under advisory lock 727001. The applied versions are rows in `schema_migrations`.
- There is no separate migrate command. Starting the app against an empty database is how you migrate it. To run only the migration check that CI runs: `go test -count=1 -run '^TestMigrateIdempotent$' ./db` with `TEST_DATABASE_URL` set.
- File naming and rollback are in [migrations.md](migrations.md).

## Running the app locally

1. Copy `.env.example` to `.env` in the repository root. The app loads `.env` from the current directory (`godotenv.Load`, `cmd/myapp/main.go`), so start it from the repository root: it reads `api/templates` and `api/static` by relative path.
2. Set at least `DATABASE_URL` (a Postgres you can use) and `APP_ENV=development`. `PORT` defaults to 8080. Every variable is listed in [environment-variables.md](environment-variables.md).
3. Run `go run ./cmd/myapp` and open http://localhost:8080.

What happens without each setting:

- **No `DATABASE_URL`:** the app still starts, serves `/healthz`, and shows "unavailable" pages for database routes. It never exits because the database is down (`cmd/myapp/main.go`, comment above `swapHandler`).
- **`APP_ENV=development`:** development mode (`main.go:421`). Without `SMTP_HOST`, outgoing email is printed to the server log, which is how you get a sign-in link (`internal/mail/mailer.go:122-127`). Outside development with no `SMTP_HOST`, email is off. With `SMTP_HOST` set in development, all mail goes to a built-in default inbox unless `MAIL_REDIRECT_TO` names another address or is `off` (`internal/mail/redirect.go:44-58`). `BASE_URL` may be empty in development; elsewhere sign-up emails are disabled without it (`main.go:244`).
- **Optional features** (Stripe, the assistant, storefront orders, custom domains, store PINs) stay off until their variables are set. See the "when unset" column of the reference. The development store-PIN key is a fixed built-in value (`main.go:1324`).

## Checks before a push

Exactly as CI runs them (`.github/workflows/ci.yml`, job "Build & test"), with `TEST_DATABASE_URL` set:

```sh
gofmt -l .                          # must print nothing
go vet ./...
go test -count=1 -run '^TestMigrateIdempotent$' -v ./db
go test -p 1 -race -count=1 -timeout 20m ./...
go test -count=1 -run '^TestGoldenPathSignupToFirstSale$' -v ./cmd/myapp
go build -o /dev/null ./cmd/myapp
```

`-p 1` runs one package at a time, so packages do not share the database at once. `AGENTS.md` (Checks before every push) lists `gofmt`, `go vet` and the `go test` line; CI also runs the migration check, the golden-path test and the build. Other workflows (`quality.yml`, screenshots, browser review) run extra checks that this page does not describe.

## Tests that skip

- **No `TEST_DATABASE_URL`:** every test that needs Postgres skips with "TEST_DATABASE_URL not set" (217 call sites in the tests). Without the variable, `go test ./...` passes but proves little about the database.
- **No Chrome:** browser tests (`*_browser_test.go`, `cmd/myapp/assistant_browser_test.go`) skip with "needs Chrome" or "needs TEST_DATABASE_URL and Chrome". Chrome is found from `CHROME_PATH`, then `google-chrome`, `chromium`, `chromium-browser` or the macOS Chrome path (`assistant_browser_test.go:48`). When the environment variable `CI` is set, a missing Chrome or database fails these tests instead of skipping them.
- **Screenshots:** `TestScreenshots` skips without `SCREENSHOT_DIR` ([screenshots.md](screenshots.md)).
- **Performance gate:** skips unless `PERF=1` and `TEST_DATABASE_URL` are set (`cmd/myapp/perf_test.go:42`, [performance-verification.md](performance-verification.md)).
- **Time zone data:** a few tests skip when the system has no time zone database. The binary embeds its own (`time/tzdata`).
- **Restore drill tests:** skip when the `pg_dump` or `pg_restore` major version they need is not installed.

## Not established from the repository

- A supported operating system or editor setup.
- A one-command start (there is no Makefile or `docker-compose.yml`).
- Whether `go test ./...` without Chrome passes cleanly on a fresh machine: the skip rules above say it should, but it was not run.
