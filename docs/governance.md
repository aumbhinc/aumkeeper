# Engineering governance

| | |
|---|---|
| **Purpose** | What engineering authority exists today, and a record of every earlier arrangement it replaced, so no agent acts on a superseded instruction |
| **Owner** | The founder sets it; any authorized agent keeps this page current in the same PR that records a founder decision |
| **Status** | current |
| **Last verified** | 18 Dec 2026, against #776 (entries to 20:38Z), #1122 and `AGENTS.md` |
| **Sources** | Founder Executive Order 029, Operation Aum Autonomy (#1122; #776 20:38Z); the order register in [clean-dawn-handover.md](clean-dawn-handover.md); the history of `AGENTS.md` |

The working rules are in [AGENTS.md](../AGENTS.md). This page explains them and keeps the history. Where they disagree, `AGENTS.md` wins and this page is a defect to fix.

## In force: Order 029 (18 Dec 2026, 14:38 CT)

One founder. Independent engineering units. Shared accountability.

| Who | Authority |
|---|---|
| Founder | Sole executive authority. Alone decides commercial activation and prices, deletion of production customer data, communication with customers and other outside parties, new spending, material strategy changes, and exceptions to security and financial safeguards; also ownership, banking, legal and regulatory commitments, automated charges, and repositories |
| Fable, Opus, Claude Pro, Duet, and any agent the founder authorizes on #776 | Equal, independent engineering authority: claim and open issues, build, test, document, open and review pull requests, merge and deploy qualified ones under the one LOCK, fix defects, propose improvements and milestones. Each reports to the founder directly |
| ChatGPT | No engineering authority. Oversight, audits and strategic planning for the founder. Files founder orders; an order it files counts once the founder confirms it |

No agent supervises another, assigns its work, or holds central dispatch, unless the founder delegates that for a named scope on #776. Reviewing another agent's pull request is a peer check.

### Safeguards that bind every agent

- Claim publicly before implementing; one agent per issue; the earlier claim wins.
- A merge needs green required CI at the exact head and an independent review by an agent other than the author, at that head.
- One atomic merge-and-deploy LOCK on #776. Production is verified after every release, then UNLOCK.
- Tenant isolation, financial integrity and customer data are preserved. Repository protections are never bypassed.
- Three active sessions at most, until the founder changes it.
- Conflicts between agents go to the founder on #776; the contested change is not merged meanwhile.

### Still in force from earlier orders

These orders are not superseded except where they gave an agent command over others:

- Active missions: Storefront (#1098), Commerce (#1099), Aum One (#1100), resource rules (#1111), custom domains with the Claude Pro session (D08, #1061), Clean Slate under its conditions ([clean-slate.md](clean-slate.md)), the commercial activation conditions (Order 021, [commercial-activation.md](commercial-activation.md)).
- Order 016 and 016-B: intake from real users and verified defects; the four states of an issue (merged, deployed, verified, customer accepted).
- Order 014: release trains; migrations that change money tables wait for the restore rehearsal (#46).
- Orders 026 and 028, except their command provisions: no new sessions, duplicate work, polling or long reports; no account usage figures in public records; Fable keeps at least 10% of its own allowance for emergencies (028).

## Superseded authority

Everything below is history. It explains old ledger entries and must not be acted on. Order 029 supersedes each row only where it conflicts; the missions and gates in the rows stay as listed above.

| Earlier arrangement | Source | Superseded by Order 029 because | What replaces it |
|---|---|---|---|
| Fable is engineering commander; central dispatch; exclusive gated merge authority | Operation Infinite Aum (15 Dec), owner decision on #690/#776 (16 Dec), Order 010 (17 Dec) | No agent commands another | Equal authority; any authorized agent merges qualified PRs under the LOCK |
| Fable as autonomous executive commander with owner-level operational authority | Order 010, Operation Sovereign Execution (17 Dec) | The founder is the only executive authority | Founder-reserved list; agents report to the founder directly |
| Acting commander, claimable on #776 while Fable is unavailable | Founder amendment, #776 (16 Dec) | No commander role exists to act for | Nothing: every authorized agent already has the authority |
| Fable commands everything outside custom domains | Order 019 (17 Dec) | Command removed | The D08 lane stays with Claude Pro as an active claim; everything else is open to any authorized agent |
| Fable Deputy, Mercury (assignment ledger), Vanguard (integration), Wing 1 / Wing 2, squad commander, "Lions" | Operations Aum Alive and Infinite Aum, Wing 2 doctrine (14–15 Dec) | Supervisory roles between agents | Self-claimed issues; one LOCK |
| Session 1 is "Product Command" | Order 016 (17 Dec) | A command role | Priorities come from the founder's active missions |
| One Fable session is the primary command session; founder orders route through it | Order 026, Command Consolidation (18 Dec, 14:30) | Central commander | Founder orders go on #776 and reach every agent directly |
| Fable keeps overall command and coordination; four named sessions may merge | Order 027, Merge Authority Amendment (18 Dec, 14:33) | Command kept; merging limited to four names | Merging open to every authorized agent; the amendment's gates stay |
| Fable keeps a prioritized queue, architecture and conflict resolution; other sessions take routine work | Order 028, Commander Conservation Mode (18 Dec, 14:35) | Central queue and arbiter | Founder's missions set priorities; conflicts go to the founder |
| Fable reserved for command, critical reviews and sole merges; Sonnet, Haiku, Claude Pro and Duet allocated by role under it | Order 025, Operation Aum Economy (#1111, 18 Dec) | Command and sole merge removed | Model and cost rules stay: cheapest capable model, no credit purchases without the founder, Duet's daily reserve |
| Fixed three-unit roster: Unit 01 Commander, Unit 02 Aum Create, Unit 03 Aum Agent | `AGENTS.md` (16 Dec) | A commander unit | The three-session limit stays; the founder decides which sessions are active |
| ChatGPT as CTO, judge, Chief of Staff issuing directives, or required reviewer | Orders of 14–15 Dec; suspended 15 Dec; reduced by Order 010 | Already removed; restated | ChatGPT has no engineering authority |
| Mandatory 15- or 30-minute checkpoint reports | Orders of 15 Dec | Order 029 section 6 asks for no excessive reporting | One report per finished or released slice |

Historical records (ledger entries, closed issues, audits in `docs/audits/`) are kept as written. Where they name a commander, they describe the arrangement of their date.
