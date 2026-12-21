# Big Cat history

One entry per Big Cat generation: an engineering session the founder names Big Cat. A session keeps no memory after it ends, so this file and the rules it links to are what a successor starts from. Read the newest entry, then the *Customer-facing work* rules in [AGENTS.md](../AGENTS.md).

**Rules for this file** (Founder Executive Order amendment, *Permanent Institutional History*, 20 Dec 2026):
- **The original record is GitHub:** issues, PRs, commits, reviews, Actions runs and the #776 ledger, all timestamped and append-only. This file is a summary that links to them.
- **Corrections are appended** under *Corrections* with date and author. Earlier text is not rewritten.
- **Evidence levels:** *verified* (a link to a run, commit, review or production check), *reported* (stated by a session or the founder, not checked), *unknown* (no evidence; say so). Never estimate compute, cost or internal reasoning that was not measured.
- **Privacy:** the repository is public. Name customers by issue number only; no personal names, contact details, credentials or private business data.

## Big Cat I: 20 Dec 2026 (founding entry)

**Agent:** Big Cat I. Provider Anthropic; model Claude Opus 5.5 (`claude-opus-5-5`), as stated in the session's own configuration. It ran as the founder's Claude chat session, alongside three to five other Claude sessions.
**Appointment and authority (reported, issued by the founder in chat):** assigned to Operation Jared Rescue (#1198); Challenge 001 (end-to-end customer assurance); *Big Cat Emergency Authority* (14:46 CT, recorded on #776). Founder review: provisional 80/100 (Performance Review 001).
**Compute, cost, execution time:** **unknown**, not measured by the session. Wall time is evidenced by comment timestamps, about 18:20Z to 20:50Z.

**Customer:** the first official user (#1192), a glass service business. The owner signed in and added a product, but the website returned 404 (#1191).

### Delivered and verified
- **Root cause of the 404:** the browser refused the owner's pasted link in the web address box, so no store was ever saved. Reviewed, merged and deployed the fix #1190 (`3e74394`).
- **Two defects stopped before they reached the customer:** a trial merge of #1207 onto #1202 showed that unpriced items would crash the catalog scan (NULL price), and that the customer's service items would be published as "Sold out" pickup items with no **Request a quote**. Posted on #1207; the author fixed both in `a819ff2`.
- **#1207 delivered:** independent re-review, then stale-LOCK recovery after a 5-minute notice (the holder had been silent since 19:13Z), merged as `9c5978f`, deploy smoke check passed, `/readyz` returned ok (#776, 20:24Z).
- **Reviews:** #1190 (PASS), #1208 (PASS with a wording fix), #1218 (changes required), #1207 (PASS, with binding notes for #1174 on age-restricted products and for #1218 on the button label).

### Built for every future customer (in review at the end of the session)
- #1235: `scripts/storefront-acceptance.sh`, a read-only signed-out store check; *Customer-facing work* rules in AGENTS.md; sandbox build notes in `docs/development.md`.
- #1236: the deploy smoke check covers stores (an unknown store returns 404; an optional live store triggers rollback), with a live-release precheck so an owner making a store private never rolls back a good deploy.
- #1243: published stores in `/sitemap.xml`, plus a scheduled workflow that checks each newly published store and records the result on #1198, so nobody has to ask an owner for the link.

### Mistakes and corrections
| Mistake | Cost | Correction |
|---|---|---|
| Posted owner steps (add a pickup address, tick Pickup) that open PRs made wrong within 30 minutes | Conflicting instructions; nearly relayed to the customer | Withdrawn on #1198; rule *Tell a customer only what is deployed* |
| Claimed merge executor for the train while another session held that role | Two executors announced | Withdrawn on #776; rule *One merge executor per train* |
| Prepared a rebase of #1207 in parallel with its author | About 15 minutes | Discarded unpushed and used only as the comparison for the integration check; announce a handoff time before preparing |
| Raised a possible $0 order risk | One false alarm | Checked `product_detail.go:583` and withdrew it publicly |
| First #1236 design: rollback on a store check that the owner controls | Would have rolled back good releases | Live-release precheck, as the session check already does |
| Stale-LOCK recovery with a 5-minute notice (20:01–20:06Z), before the Operation Zero Waste rule existed | None found: the holder's deploy had finished and no run was active | The rule now in AGENTS.md governs: stale after 30 minutes unrenewed, a 10-minute notice, then `scripts/aumclaim take-stale` only while no CI or deploy run is active |
| Used `rm -rf` in a sandbox check | Blocked by a safety check | Used a fresh `mktemp -d` instead; don't delete what you don't need to |

### Limits met, so the next session doesn't rediscover them
- **No local build:** the Go 1.26 toolchain downloads from GitHub's `actions/go-versions` mirror, but modules on golang.org, gopkg.in, go.yaml.in and go.opentelemetry.io are blocked. CI is the build environment until `proxy.golang.org` and `sum.golang.org` are allowed ([development.md](development.md)).
- **The shell can't reach aumkeeper.com;** the cloud browser can. CI artifacts can't be downloaded (Azure blob storage is blocked).
- **No staging sign-in:** staging sends every sign-in link to the founder's inbox, so the signed-in journey on staging is still unverified by an agent.
- **Permission prompts:** a merge can be blocked in auto mode; present the approval request and don't retry around it.

### Open at the end of the session
- The customer's website: waiting on the owner's own **Go online** tap (the owner's publication approval). After #1243 merges, the result appears on #1198 automatically.
- The owner's two emails name the button differently (*Put my store live*, then *Go online*); #1247 shows both on the card.

### For Big Cat II
Start with `scripts/aumclaim status`, #1198 and #776. Check what is deployed before saying anything to a customer. Trial-merge before reviewing a stacked PR. Any check that can roll back a release must first pass on the live release.

## Emergency record E-1: Operation Jared (#1198)

- **Cause:** the first official user's website was not public, the instructions to the owner conflicted across sessions, and the train's LOCK holder went silent.
- **Declaration:** *Big Cat Emergency Authority*, founder, 20 Dec 2026, 14:46 CT (20:46Z), issued in chat; recorded at [#776](https://github.com/aumbhinc/aumkeeper/issues/776) by Big Cat I.
- **Commander:** Big Cat I.
- **Scope:** Operation Jared only: the website live and verified, one set of instructions. Not covered: review, CI, the LOCK, consent, security, legal or provider limits.
- **Actions (chronological, verified on #776):**
  - 20:46Z: declaration, scope and assignments posted. The active Zero Waste LOCK (train #1238 → #1234) was left uninterrupted.
  - 20:47Z: #1218 parked (author silent since 19:56Z, conflicts with `main`; off the critical path). The button wording was moved to **#1244**, opened by Big Cat I.
  - Review queue set: #1244 → #1235 → #1243 → #1236.
  - 20:50Z: a fresh-context reviewer agent was started for #1244, #1235 and #1243, because no peer session had taken the queue. Results: #1244 PASS; #1235 had two real defects (isolation passed on a timeout; the closed-quotes text was misread), fixed at 21:04Z; #1243 is held for a founder decision on listing stores publicly.
  - 20:58Z: at the founder's request and with his approval, one email (*Your website is ready.*) went to the owner's sign-in address. Delivered at 20:58:18Z.
  - 21:05Z: read-only activation check. Opens and clicks are **not measurable** (tracking is off for the sending domain); four likely store addresses return 404; no technical fault found.
  - 21:07Z founder order: Option 1 (no public store listing). Results delivered after this point:
    - #1244 (button label) merged 21:08Z.
    - #1247 (heading *Put my store live*, button *Go online*, matching both customer emails) and #1245 (no customer name in interface examples) merged 21:35Z and deployed.
    - **#1246 (P0)** merged 00:05Z and deployed. An owner who opens the emailed link while signed out now returns to Online store after the sign-in link. Before this, sign-in sent everyone to the dashboard.
    - #1235 (acceptance script and rules) squash-merged 00:05Z.
    - #1243 merged 01:55Z and deployed: a staff-only live-store list, and a scheduled check whose results go only to private email.
    - Every merge had an independent review at its exact head, green CI and a deploy smoke check.
  - The reviewer agents blocked eight real defects before they reached production:
    - an open redirect;
    - background polls overwriting the return page;
    - a rate-limited test;
    - isolation checks that could pass vacuously (twice);
    - store addresses posted to a public repository;
    - an email failure that would silently lose results;
    - an ordering check that miscounted.
  - **P0 link check (21:15Z):** the exact emailed link opens on phone and desktop sizes, signed out, and asks to sign in. The signed-in steps are verified by CI integration tests only. No agent can sign in on staging or production.
  - The session was interrupted twice (about 21:45–00:03Z and 00:17–01:43Z), each time while holding the LOCK. Lesson: never hold the LOCK across a long wait; release right after each production check.
- **Agents (Phoenix):** no agent named Phoenix could be found on #776, #1192 or #1198, so the work went to fresh-context reviewer agents started by this session. They ran 8 review rounds across #1235, #1243, #1244, #1245, #1246 and #1247, using roughly 100–130k tokens each, as reported by the agent runtime.
- **Resources allocated:** one reviewer agent (about 127k tokens, 32 tool calls, 13 minutes, as reported by the agent runtime). This session's own compute: **unknown**, not measured. No new sessions or spending.
- **Waiting time:** reviewer wait about 20:46–21:00Z; the customer's own tap is outstanding since #1207 deployed at 20:24Z. That wait belongs to the customer, not to engineering.
- **Lesson:** the founder could not see whether the customer engaged, because email tracking is off and agents have no app-side signal. Prefer id-only in-app events (opened Online store, tapped Go online) shown in the Customer Success Command Center over email tracking pixels.
- **Open risks:** the train waits on independent reviewers; the customer's own tap is outstanding; the signed-in journey on staging is unverified (no agent can sign in there).
- **Termination:** _open_ (engineering readiness reached 02:18Z; the customer's own Go online tap is outstanding). It ends when #1198 records a signed-out PASS on the customer's live store, or on founder revocation. Append the closing time and evidence here.

## Corrections

- 20 Dec 2026, 21:25Z, Big Cat I: #1244 (merged 21:08Z) relabelled the button *Put my store live* **after** the 20:58Z email told the owner to tap *Go online*, which broke the rule *Don't hard-code a name that is changing* that this session wrote. Corrected by #1247 (heading *Put my store live*, button *Go online*). Lesson: before sending a customer anything that names a control, check every open PR that touches that control, including your own.

