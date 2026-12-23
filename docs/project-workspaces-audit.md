# Project workspaces: audit against business memory and Aum Create artifacts (AG3-01, #955)

Parent: #651 (Aum Agent), #642 (memory). Read-only audit: no product code changes. Base: main bec8906. Historical: written before the memory slice merged. The memory section below was updated on 18 Dec 2026; the rest still describes main at `bec8906`.

## Terms

In the code, `workspace_id` means the **business** (tenant). A "project" in this document is a new, smaller thing inside one business: a named group of Aum sessions with shared instructions, shared knowledge, attachments and artifacts. Nothing in `main` models projects yet.

## What exists

### Sessions (reuse as is)
- `aum_objectives`, `aum_objective_tasks`, `aum_objective_events` (`db/migrations/202612160400_aum_objectives.up.sql`). All three carry `workspace_id`; tasks and events use a composite FK `(workspace_id, objective_id)`, so a row cannot point at another tenant's objective.
- Store: `internal/aum/objective_store.go` (`Create`, `Get`, `Events`, `Claim`, `Approve`, `Cancel`, `List`). `List` returns `aum.Session` (`internal/aum/objective.go`). Idempotency key is unique per workspace.
- Session UI: `GET /aum/sessions` (`api/handlers/aum_sessions.go`); detail, approve and reject are open in PR #968; the planner is in PR #971.
- There is no grouping column: a session cannot belong to a project today.

### Business memory (#642, merged on main)
- Table `aum_memories` (`db/migrations/202612172200_aum_memory.up.sql`): `workspace_id`, nullable `user_id` (NULL = shared, set = private), `kind` including `project`, `source` (person or aum), `source_ref`, `status` (proposed/active/superseded), `supersedes` chain, `expires_at`, `basis` (stated/assumption). Shared writes are owner/admin only; Aum can only propose; a person confirms; forget deletes the whole chain.
- Code on main: `internal/aum/memory/{memory,store}.go`, tools `recall_business_context` and `propose_memory` in `internal/aum/context_tools.go`, routes `/aum/memory*` in `api/handlers/aum_memory.go`.
- Historical, at the time of the audit and not re-checked since the merge: #757 and #879 both add `internal/aum/memory`, `context_tools.go` and an `aum_memory` migration (different numbers: 202612152300 vs 202612160500). They conflict. Per the #879 description, #879 supersedes the memory part of #757; #757 keeps advice and outcomes (`internal/aum/advice`).
- Historical, not re-checked: gaps left on #642 by #879: no review screen, recalled memory is not fed into the chat answer path, no scheduled `PurgeExpired`, no cross-session handoff.

### Aum Create artifacts (Store Studio, main)
- `storefront_studio_drafts` (one row per workspace, `revision` guard, 16 KB JSON limit) and `storefront_versions` (immutable, `UNIQUE (workspace_id, version)`, `source` draft or rollback, `restored_from`) in `db/migrations/202612170010_storefront_studio.up.sql` and `202612170020_storefront_versions.up.sql`.
- Handler `api/handlers/store_studio.go`, routes `/online-store/design` (`cmd/myapp/main.go`), assistant side `internal/assistant/store_studio_draft.go`.
- This is the only artifact store. It is purpose-built for one theme per business, not generic. Its pattern is the one to copy: draft row with optimistic revision, immutable numbered versions, rollback as a new version.
- Other draft storage: `assistant_drafts` (kind `sale` only, version-bound approval, `client_token` idempotency).

### Attachments
- No attachment store. `POST /assistant/invoice-photo` and `/assistant/product-photo` (`api/handlers/invoice_photo.go`) read an upload, send it to the model and return a draft; the image is not kept.
- `customer_photos` (`202612121000_customer_photos.up.sql`) keeps one JPEG per customer as `BYTEA`, max 512 KB. It is the only stored binary, and it is not general.

## Findings

1. **Memory already has the knowledge model.** `kind='project'`, provenance, review, correction, retention and private/shared scoping cover "shared knowledge" for a project. A second knowledge store would duplicate #642 and its tenant tests. Projects should reference memory, not copy it.
2. **Projects need one new parent row and one nullable link, not a new engine.** Sessions already have the execution, approval and event trail (#641). A project is `workspace_id`, name, instructions, status. Sessions and memories get an optional `project_id`.
3. **Artifacts need a generic version of the Studio pattern.** Studio versions only a theme. Documents, drafts and other outputs need a generic table with the same draft/version/rollback semantics; otherwise each feature copies the Studio tables again.
4. **Attachments have no home.** Any attachment feature needs a bounded, validated, tenant-scoped blob table (type allow-list, size cap, content sniff, retention, deletion with the project).
5. **#757/#879 must be settled first.** Slices that touch memory depend on #879 merging (and #757 being reduced or closed), or they will conflict on the same package and migration.
6. **Tenant and person scoping rules to carry over.** Every new table needs `workspace_id`, composite FKs where a child points at a parent, and a cross-tenant test (404, not 403, for another business). Memory private-to-person rule applies: a project member list must not expose another person's private memory. Forget/delete must cascade to project-linked memory and artifacts, and Aum must never mark an artifact "done" without an executor-verified step.

## Proposed design (plan)

- `aum_projects(id, workspace_id, name, instructions text <= 4000, status active/archived, created_by, created_at, updated_at)`, `UNIQUE (workspace_id, id)`.
- `aum_objectives.project_id` nullable, FK `(workspace_id, project_id)` to `aum_projects`; `aum_memories.project_id` nullable, same FK. Shared memory with a project is visible to people who can see the project; private memory stays private.
- `aum_artifacts(id, workspace_id, project_id, kind, title)` plus `aum_artifact_versions(artifact_id, version, body jsonb or text, source draft/rollback, created_by_session, created_by_user)`, following `storefront_versions`. Storefront theme may later become one artifact kind; do not migrate it in this program.
- `aum_attachments(id, workspace_id, project_id, name, mime, size, sha256, data bytea or object key, uploaded_by)` with a size cap and MIME allow-list; extracted text goes into memory only as a proposed memory a person confirms.
- Instructions are read by the planner (#971) at plan time and passed as context with provenance; they are data, never commands that skip approval.

## Slice list (suggested follow-ups; not created as issues)

| Slice | Content | Depends on |
|---|---|---|
| AG3-02 | Land memory: merge #879, reduce #757 to advice/outcomes, renumber migration if needed | commander |
| AG3-03 | `aum_projects` table, repository, create/list/archive routes, owner/admin write, member read, tenant tests | none |
| AG3-04 | `project_id` on sessions; list sessions by project; planner gets project instructions | AG3-03, #971, #968 |
| AG3-05 | `project_id` on memory; project-scoped recall in `recall_business_context` | AG3-02, AG3-03 |
| AG3-06 | Generic artifacts with versions and rollback, following the Studio pattern | AG3-03 |
| AG3-07 | Attachments: validated upload, tenant-scoped storage, retention and delete | AG3-03 |
| AG3-08 | Project page UI at 390 px and desktop: sessions, knowledge, artifacts, files | AG3-04..07 |
| AG3-09 | Deletion and retention: archive/delete a project cascades to links, artifacts, files; scheduled purge | AG3-05..07 |

AG3-03, AG3-06 and AG3-07 can run in parallel after AG3-03's table exists. Each needs a migration with its own number and a `.down.sql`, and entries in `docs/action-coverage.json` and `docs/tenant-isolation-audit.md` for any new route or tool.

## Not verified

This audit read code on `main` and the diffs of PRs #879 and #757 through the GitHub API; nothing was built or run. PR contents may change before merge.
