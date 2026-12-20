# Big Cat history

One entry per Big Cat generation: an engineering session the founder names Big Cat. A session keeps no memory after it ends, so this file and the rules it links to are what a successor starts from. Read the newest entry, then the *Customer-facing work* rules in [AGENTS.md](../AGENTS.md). Facts only; every claim links to its evidence.

## Big Cat I: 20 Dec 2026 (founding entry)

**Session:** the Claude founder chat (Opus) assigned to Operation Jared Rescue (#1198), running alongside three to five other Claude sessions. Founder review: provisional 80/100 (Performance Review 001).

**Customer:** Jared, owner of Kramer Glass (a glass service business), the first official user. He signed in and added a product, but his website returned 404 (#1191).

### Delivered and verified
- **Root cause of the 404:** the browser refused his pasted link in the web address box, so no store was ever saved. Reviewed, merged and deployed the fix #1190 (`3e74394`).
- **Two defects stopped before they reached him:** a trial merge of #1207 onto #1202 showed that unpriced items would crash the catalog scan (NULL price), and that his service items would be published as "Sold out" pickup items with no **Request a quote**. Posted on #1207; the author fixed both in `a819ff2`.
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
- Jared's website: waiting on his own **Go online** tap (his publication approval). After #1243 merges, the result appears on #1198 automatically.
- The button reads **Go online** while his email says "Put my store live"; the label change rides with #1218.

### For Big Cat II
Start with `scripts/aumclaim status`, #1198 and #776. Check what is deployed before saying anything to a customer. Trial-merge before reviewing a stacked PR. Any check that can roll back a release must first pass on the live release.
