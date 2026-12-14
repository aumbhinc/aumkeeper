# What lives in one machine's memory

Production runs two app machines (#607), replaced one at a time on deploy. A request can land on either machine, and a deploy restarts them one at a time. Anything that must hold across requests therefore lives in Postgres, not in a machine's memory. This is the audit, December 2026. Recheck it when adding a cache, a counter or a background loop.

## Shared through the database

| State | Where it lives | Why it is safe |
|---|---|---|
| Sessions and sign-in links | `sessions`, `login_tokens` | Any machine can read them. |
| Rate limits (sign-in, store PIN, storefront, uploads, assistant, invoice and catalog email) | `RateLimitStore` (repository) through `handlers.RateLimiter.WithStore` | One count per key across machines. If the store fails, a machine falls back to its own count for that request and logs it. |
| Catalog emails per workspace (30 an hour) | Same shared store, key `catalog-email` | Was per machine until this audit, so two machines would have allowed 60. |
| Double-submit protection for sales and returns | Token columns with unique constraints | The second submit finds the first one's row. |
| Pickup emails | `pickup_notifications`, claimed with `FOR UPDATE SKIP LOCKED` | Every machine runs the sender; a row is sent by one of them. |
| Owner recommendations | Daily keys on insert | Both machines refresh; duplicates are ignored. |
| Migrations | `pg_advisory_lock` in `db.Migrate` | Only one machine migrates at a time. |

## Per machine, on purpose

| State | Effect with two machines |
|---|---|
| Error alert de-duplication (`internal/alerts`: once per 10 minutes, 10 an hour) | The same alert can arrive once from each machine. Acceptable: alerts are rare, and a second copy says both machines see it. |
| Local fallback counts in `RateLimiter` | Only used while the database is unreachable, when nothing else works either. |
| Parsed templates, icons, lookup tables | Read-only, built at start. |
| Dashboard query fan-out (`dashboard_service.go`) | Goroutines inside one request. |

## Rules for new code

- A counter, limit or "already done" flag that must hold across requests goes in Postgres (use `RateLimitStore` for limits).
- A background loop must be safe to run on every machine at once: claim work with `FOR UPDATE SKIP LOCKED` or make inserts idempotent.
- Never keep a user's data in a package-level map.
