# Action coverage manifest

`docs/action-coverage.json` lists everything a person can do in the app's HTML. For each action it records the route, the service that does the work, the assistant tool that can do it (if there is one), who may do it, how far the assistant may go, and its status (#694).

`internal/assistant/action_coverage_test.go` enforces it. The test runs with `go test ./internal/assistant` and fails when:

- a page or script can send an action that the manifest does not list,
- a route that can change data (any method except GET or HEAD, or no method at all) has no manifest entry,
- an entry's `route` is not the route that the app's own `ServeMux` would pick for that address,
- an entry names a tool that is not in `assistant.Tools`, or names a tool without being `supported` (no false advertising),
- an entry names a service type that does not exist,
- an `/admin` action, or any `platform-admin` entry, is not `exception:platform-admin` with no tool. Tenant AI never gets platform-admin rights,
- a form or script entry is no longer sent by any page (a stale entry).

## What the test reads

- **Forms**: every `<form>` in `api/templates/**` and `api/handlers/commerce_pages/*.html`, plus every `<button>`/`<input>` with `formaction`. A form with no method is GET, and `method="dialog"` forms never reach the server. Template branches (`{{ if }}…{{ else }}…{{ end }}`) are expanded. Other template values become `{}`, and query strings and fragments are dropped.
- **Scripts**: `fetch(` calls in those templates and in `api/static/**/*.js` that use a method other than GET or HEAD. A method set from a variable (`{ method }`) counts as POST.
- **Routes**: every `mux.Handle`/`HandleFunc` and `shopMux.Handle`/`HandleFunc` in `cmd/myapp` and `api/handlers`, including `for _, p := range []string{…}` loops and string constants. A pattern the reader cannot work out fails the test, so keep route patterns as literals or constants.

## Entry fields

| Field | Meaning |
|---|---|
| `key` | `METHOD /path` with template values written `{}`. A form with no action is `METHOD <self> file#id`, and a computed action is `METHOD <dynamic> file#id` (or `#n`, counting only such forms without an id in that file; a script request is `#fetch(<expression>)`, named by the start of its address expression). Route-only entries use the route's own pattern, with `ANY` when it has no method. |
| `surface` | `form`, `script` or `route` (no HTML sends it, for example a webhook). |
| `paths` | Only for `<self>`/`<dynamic>`: the real addresses. The first decides `route`. The others must be served by routes that other entries classify. |
| `route` | The `ServeMux` pattern that serves it. Prefix patterns such as `/orders/` mean the handler dispatches inside. |
| `job` | The customer job, one of `jobs` (signup-to-first-sale, purchasing, daily-reconciliation, customer-follow-up, team-operations, storefront, account-and-data, platform-admin, public-site). |
| `service` | The type that does the work: `services.X`, `repository.X` or `handlers.X`. It must exist. |
| `tool` | An `assistant.Tools` name, or empty. |
| `permission` | `public`, `guest-link`, `signed-in`, `store-device`, `member`, `owner-admin`, `owner`, `platform-admin` or `system`. |
| `autonomy` | `none`, `read` or `draft-approve` (the assistant prepares and a person confirms). It must match the tool's own autonomy. |
| `status` | `supported`, `blocked:<reason>` or `exception:<auth\|physical\|external-consent\|platform-admin\|read-only>`. |

Blocked reasons in use: `no-typed-tool` (eligible, but no tool yet), `no-receive-adapter`, `money-reversal`, `payroll-approval`, `external-send-approval`, `access-change`, `owner-decision`, `destructive`, `person-only` (a person reviews or deletes what Aum stores; deliberately no tool).

## Updating it

1. Add the form, button or route as usual, then run `go test ./internal/assistant -run ActionCoverage`. The failure names each unmapped action.
2. To see everything the test finds, with `+` marking what the manifest lacks:
   `ACTION_COVERAGE_DUMP=1 go test ./internal/assistant -run ActionCoverage -v`
3. For starting entries with `key`, `surface` and `route` filled in:
   `ACTION_COVERAGE_SKELETON=/tmp/new.json go test ./internal/assistant -run ActionCoverage`
   Copy them into `actions` and classify each one by hand. Read the handler's role checks for `permission`. Never mark an entry `supported` unless a tool in `assistant.Tools` really does the job.
4. When you add a tool, add it to `assistant.Tools` (with its intent and endpoint). Then change only the entries it really covers to `supported`.
5. Bump `version` when you change field meanings, not when you add entries.

## Version 1 (2026-12-14)

| Job | Actions | Supported | Blocked | Exception |
|---|---|---|---|---|
| signup-to-first-sale | 23 | 7 | 8 | 8 |
| purchasing | 14 | 2 | 10 | 2 |
| daily-reconciliation | 12 | 0 | 6 | 6 |
| customer-follow-up | 21 | 0 | 18 | 3 |
| team-operations | 51 | 0 | 40 | 11 |
| storefront | 13 | 0 | 9 | 4 |
| account-and-data | 17 | 0 | 10 | 7 |
| platform-admin | 5 | 0 | 0 | 5 |
| public-site | 11 | 0 | 0 | 11 |
| **all** | 167 | 9 | 101 | 57 |

The four typed tools today are `record_sale` (draft, a person confirms), `product_photo` (draft of a product record), `supplier_invoice` (reads a typed or photographed invoice into lines, receives nothing) and `gross_profit` (read). Purchasing has no supplier or purchase-order pages yet. Its only writes are stock changes, counts, packs, tiers and imports.

Not covered yet: sub-actions that prefix handlers (`/orders/`, `/products/`, `/invoices/`, …) accept but that no page sends, `<a>` navigation links, `XMLHttpRequest` uploads, and per-action permission tests.
