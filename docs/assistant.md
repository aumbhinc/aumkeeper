# Command assistant

Tracking: #565 (server contract). Follow-ups: #566–#573.

Owners type or say a command ("Sell 2 green tea for cash", "What was my gross profit today?"). The server asks Claude what it means and returns a draft or a read-only query. **Nothing is saved here.** Approving and posting a draft is #567.

## Endpoint

`POST /assistant/command`, signed-in users only, JSON:

```json
{"text": "sell 2 green tea for cash", "invoice_text": "optional supplier invoice text"}
```

The response is always JSON with a `kind`:

| kind | meaning | extra field |
|---|---|---|
| `sale_draft` | products matched in this business's catalog, quantities, optional customer and payment | `sale` |
| `invoice_draft` | supplier invoice lines (description, quantity, unit cost), each matched to the catalog with old and new cost and margin | `invoice` |
| `profit_query` | a shop-local `[from, to)` range for a gross profit question (no figures) | `profit` |
| `profit_answer` | the same, answered from the dashboard's own profit calculation: net sales, cost, gross profit and margin, with links to the report, the sales CSV and the ledger for those days | `profit` |
| `clarify` | something is missing or ambiguous; `message` is the question | |
| `unsupported` | not something the assistant does | |
| `denied` (HTTP 403) | the role may not do this | |
| `error` | `retry: true` means sending the same command again may work | |

## On the dashboard

The "Ask or tell AumKeeper" bar (`partials/assistant_bar.html`, `static/js/assistant.js`) sits under the greeting when the assistant is on. Typing works everywhere; **Speak** appears only where the browser offers dictation. Dictated words go into the text box and are never sent until Send (or Enter) is pressed, so they can be corrected first. If the microphone is blocked or missing, the bar says so and typing keeps working. Errors keep the words in the box and offer **Try again**, which repeats the same submission under the same `Idempotency-Key`; every Send is a new one. Example buttons fill the box without sending. Staff see only the sale example.

A command that is only a gross profit question for a named period, such as "What was my gross profit today?", is answered without a model call (#1473).

Profit answers never guess. With any sale or return missing a cost there is no gross profit figure, only the count of records to fix; with no sales the margin is left out. Every answer says gross profit is not net income.

## Reviewing and recording a sale (#569, #567)

A sale draft is saved (`assistant_drafts`) and shown as a review card: each product with its current price and stock before → after, a "Paid by" choice, and the server's totals. Changing a quantity or the payment turns Confirm off until **Update totals** reprices it on the server; each edit bumps the draft's version, so an old preview can't be confirmed. **Cancel draft** changes no business records.

**Record sale** places the sale through `OrderService.CreateSale`, the same path as the order page, using the draft's one-time order key:

- The draft is locked (`posting`) first, so it can't be edited mid-confirmation. A confirmation interrupted after that resumes safely.
- Repeated or simultaneous confirmations return the same order; only one is ever placed.
- If prices or stock changed, nothing is placed: the card shows the new figures and the draft stays open.
- The order's creator is the signed-in user; the draft records who confirmed it, when, and the order it placed.

Endpoints (session workspace only): `GET /assistant/drafts/{id}`, `POST /assistant/drafts/{id}` (edit), `POST /assistant/drafts/{id}/cancel`, `POST /assistant/drafts/{id}/confirm`, each with the draft's `version`.

## Invoice photos (#566)

Owners and admins tap **Invoice photo** in the command bar (on a phone it opens the camera). `POST /assistant/invoice-photo` takes a multipart `image` (JPEG, PNG, GIF or WebP, up to 5 MB, checked by decoding it as for product pictures) and answers JSON: `message`, and either `draft` or `retake`/`retry`.

- **What is read:** supplier, invoice number, each goods line (item as printed, quantity, units per case, unit cost, line total), subtotal and total. Amounts are cents. Shipping, tax, deposits and discounts are not lines.
- **Uncertain fields** are listed per line and for the header: anything the model marked unclear, anything out of range or not a plain amount (dropped, never guessed), and every figure in a sum that does not add up (quantity × unit cost ≠ line total; lines ≠ subtotal, or ≠ total when no subtotal is printed). Each mismatch also gets a sentence in `problems`. The page shows the photo beside the editable lines and marks these fields.
- **Another currency** → 422 with a question in `message` and no draft (docs/currency.md).
- **Failures:** not an image → 400; over 5 MB → 413; nothing readable (blurry, cut off, not an invoice) → 422 with `retake`; provider error or timeout → 502 with `retry` and `retake`. The command bar keeps the typed text in all cases.
- **Nothing is recorded.** "Use these lines" sends the corrected lines as `invoice_text` to `POST /assistant/command`, which only proposes an invoice draft. Receiving stock is a separate, approved step (#572, #567).
- **Access:** session workspace only; members and store logins get 403 before the photo is read. 20 requests per minute, shared with commands.

### Retention and deletion

The server does not store invoice photos. The upload is read into memory for the one request (multipart spill files are removed before the model is called), sent once to the Claude API, and dropped when the response is written; the response is `Cache-Control: no-store`. The page shows the owner's own copy from the browser (a `blob:` URL), which is released when they pick another photo or leave the page. Nothing to delete afterwards. Under Anthropic's commercial terms API inputs are not used for training; see their data-retention policy for how long the provider keeps request logs. If a future change keeps the original for audit, it must be stored per workspace, served only to that workspace's owners and admins, and deleted with the workspace.

## Matching supplier invoice lines (#572)

An `invoice_draft` matches every line to this workspace's catalog and shows what the new cost does to the margin. It is read-only: nothing is received and no cost changes.

- **Matching.** A SKU or barcode printed on the line wins (the product's own or one of its packs'). Otherwise the line is matched like a sale (exact name, or every word found in a name), then by a product whose whole name appears in the description. Only active products match. Each line has a `status`: `matched` (with `match`), `ambiguous` (with up to five `choices`) or `unmatched`. A line with more than one candidate is never picked for the owner; `unresolved` counts those lines.
- **Cases.** The model reports the line as printed: `quantity`, `unit_cost` of one counted item, and `units_per_case` (0 for single units). The server does the arithmetic in cents: `match.units` = quantity × units per case, and `match.new_unit_cost` = case cost ÷ units, kept to four decimals as stock receipts do. `match.pack` names the product's own pack of that size, if it has one. A pack's code on the line never gives a case size: only the invoice does (#1743).
- **Cost and margin.** `match` carries `price` (retail, per unit), `old_unit_cost` and `new_unit_cost`, and `old_margin` and `new_margin` in percent, (price − cost) ÷ price. At $10 retail a cost going from $6 to $7 shows 40% → 30% with the `margin_drop` flag, and `margin_drops` counts such lines. Other flags: `below_cost` (the new cost is at or above the retail price) and `no_price`. Both unit costs keep four decimals, and `margin_drop` is set only when the new unit cost is higher than the old one at that precision. A product with no cost on file has no old margin. `check` is the sentence shown for a line that needs a look. The new margin is at the invoice's cost; receiving averages cost with the stock on hand (#434), so the saved cost can be lower.
- **Access.** Owners and admins only, checked before the catalog is read; products, prices and costs come from the session's workspace only.
- **Receiving them (#1733).** "Receive these and record the bill" posts the matched lines, the supplier and, from a photo, the invoice number and clearly read total to `/purchasing/buy`, which opens filled in. A line read as cases goes as cases, with the case size and the cost of one case (#1743); one whose case cost is not in whole cents, or whose case size is not a possible one, is left out and listed. Lines flagged `below_cost` are left out and listed, because a case is often read as one unit. The server looks every product up again. Nothing is recorded until the owner has seen the check screen, and confirms; an invoice number already recorded can't be confirmed.
- **Not yet (#572).** Choosing the product for an ambiguous or unmatched line in the card: those are listed on the form to add by hand.

## Rules

- Business and role come from the session. The body cannot name a workspace; unknown fields are rejected.
- Members may start sales. Profit questions and supplier invoices are for owners and admins, the same people who see costs elsewhere. Invoice text from a member is not sent to the model.
- Permissions are checked before the catalog is read.
- The model's answer must match a fixed JSON schema (structured outputs), and the server checks it again: known intents only, whole-number quantities within limits, known payment methods, no extra fields. Command and invoice text are wrapped as data in the prompt.
- The router depends only on read-only interfaces; a test fails if it gains another dependency.
- Store PIN devices don't get the assistant. 20 commands per minute per address.

## Configuration

| Variable | Default | |
|---|---|---|
| `ANTHROPIC_API_KEY` | unset | Claude API key from the Anthropic Console (pay-per-use). Without it (or with only spaces) AI is off: the routes are not registered and pages show local help. Set with `fly secrets set`; never put it in a file, a log or these docs. |
| `ASSISTANT_MODEL` | `claude-opus-5-5` | Claude model ID for signed-in Aum and field drafts. |
| `PUBLIC_ASSISTANT_MODEL` | `claude-opus-5-5` | Claude model ID for the website helper on public pages. |
| `ASSISTANT_TIMEOUT` | `20s` | How long one model call may take, as a Go duration from `2s` to `60s`. Anything else is logged at startup and the default is used. |

`config.AssistantFromEnv` reads these once at startup (#901). Requests use low effort, the timeout above, and Anthropic's server-side refusal fallback.

## Not yet

- Per-business usage metering and limits for billing.
- Choosing the product for an unmatched invoice line in the card (#572); customer matching and split payments (#571).

## Aum: one assistant on every page (#604)

There is one assistant, **Aum**. `static/js/ask-aum.js` puts one round Aum button on every page: public, workspace and storefront. The shared renderer adds it to every full page, and the commerce templates load it in shop mode.

- **On a field.** Focus an input and open Aum. It works on that field: it can draft a value (AI), improve or tidy the existing text, or take dictation. The result appears as a suggestion, and nothing reaches the field until the person taps **Use**. Use checks the field's own validation and length, then fires `input` and `change`. Passwords, card, bank, tax ID, PIN and similar fields are excluded, and so is anything inside `data-no-assistant`.
- **No field focused.**
  - Public pages: questions go to the website helper (`POST /assistant/ask`). It has no sign-in, no business data, and per-visitor and site-wide limits.
  - Workspace: questions go to the command router (`POST /assistant/command`). A sale draft links to `/dashboard?draft=ID#aum`, where the dashboard's Aum bar opens it for review and confirmation.
  - Storefronts: local shopping help only.
  - With no AI key: local help everywhere.
- **Jobs first.** Aum opens with two or three suggestions for the job of the page (Christensen's jobs to be done), not a blank chat. A field gets "Write it for me" or "Improve this" and "Tidy". The dashboard gets "What was my gross profit today?". Public pages get "What does AumKeeper cost?".
- **Voice.** The mic dictates into the box, and the person checks the words before sending.
- **Wake word.** "Wake with “Aum”" is off by default and saved per browser. When on, Aum listens for its name only while the page is visible, and shows a red dot while listening. When it hears "Aum", it plays a soft Aum tone, opens on the focused field (if any) and starts dictation. Browser speech recognition may send audio to the browser maker (Chrome does), which is why it is opt-in. Shops don't offer it.
- **Dashboard.** The command bar is titled Aum (`#aum`) and is the only ask box. The quick-answer card shows only when AI is off.

### Drafting with AI

`POST /assistant/guide` is on whenever `ANTHROPIC_API_KEY` is set, unless `AUM_GUIDE=off`. It reaches the model, so it is part of Intelligent like the rest of Aum (#761): the server requires a signed-in workspace and the Aum entitlement on every request, and answers 402 on Free before any limit or model call. Public pages never offer it; there, and on Free after the first refusal, typing and dictation become the suggestion. Field drafts send only the field's label, its current value and the request, never the rest of the page. Limits: 5 per address per minute and 500 a day overall. Store logins and shops never call it. `PUBLIC_ASSISTANT=off` turns off public answers.

Local help, dashboard summaries and the practice shop work without a model. Only owners and admins can open `/assistant/practice/`.

Run `python examples/ask-aum/check_guide.py` with Playwright and Chromium to test the launcher with intercepted network calls.

## Tools run through one durable executor (#641)

Aum's typed tools (`internal/aum`) are reachable over HTTP, signed-in members only, workspace and person from the session:

- `POST /assistant/tools/{tool}` with an `Idempotency-Key` header (8 to 128 characters) and the tool's JSON input. Today: `record_sale` (saves a draft; nothing is recorded until a person confirms) and `sale_draft_status` (read).
- `GET /assistant/executions/{key}` returns the stored state. `POST /assistant/executions/{key}/cancel` stops a running request.

Every run is one row in `aum_executions`: the same key returns the stored result (`replayed: true`) and never runs the tool again; the same key with different input is a 409; a draft counts as done only after `Verify` re-reads it (`verified: true`). `POST /assistant/command` saves its sale drafts through `record_sale`, and its reply carries the `execution`. Send an `Idempotency-Key` with a command to make a retry return the same answer (the same draft) without a second model call (#1577); while the first request is still working, a second gets `error` with `retry` and `retry_after`. An error or refusal is not kept, so the same key asks again. A key used for other words is refused. Without a key each command is its own request.

## Objectives: multi-step work on the same executor (#641)

An objective is a plan of steps with dependencies that Aum carries to the end, without a second executor or registry. `internal/aum/objective.go` is the engine; `aum_objectives`, `aum_objective_tasks` and `aum_objective_events` hold the plan, its progress and its audit trail.

- `POST /assistant/objectives` with an `Idempotency-Key` header (8 to 100 characters) and `{"title", "max_parallel", "steps": [{"ref", "tool", "input", "after", "approval", "max_attempts"}]}`. A step names a registered tool, or is an `approval` step that waits for a person. `after` lists the steps it waits for. An input value `{"from": "<ref>", "path": "draft.id"}` is replaced by that step's result, and the step must list `<ref>` in `after`.
- `GET /assistant/objectives` lists sessions newest first (#949): every objective in the business for an owner or admin, only their own for anyone else. `?status=` is `running`, `blocked` (a step waits for approval), `succeeded`, `failed` or `cancelled`; `?q=` matches titles ignoring case; `?limit=` (1 to 100, default 30) and `?before=<id>` page through, and the reply's `next_before` is the next page's marker. Each row carries `blocked`, `steps_done` and `steps_total`.
- Notices (#954): when a session finishes, fails or first waits for approval, the engine writes one `aum_session_notices` row for the person who requested it, in the same transaction (unique per objective, kind and step, so a repeat is a no-op). The sessions sidebar shows a "New" mark and a count until they open the session; a mailer (`NoticeMailer`, every 30 seconds, safe on every machine) emails each notice once, claiming it before sending. No email goes for an approval already decided, a stopped session, a person who left the business, or a notice older than 24 hours. A stopped session creates none.
- `GET /assistant/objectives/{id}` returns each step's state and stored result; `GET .../trail` the audit trail; `POST .../cancel` stops it; `POST .../steps/{ref}/approve` or `.../reject` decides an approval step; `GET /assistant/objectives/summary` (owner, admin) gives completed objectives, average time to complete and how many times a person stepped in.
- Each step records the evidence it checked (#918): a tool calls `aum.NoteEvidence` with what it checked, what it found and the records it read (`product:12`, `sale_draft:7`). The executor keeps it with the run in `aum_executions.evidence`, so a replay answers with the same facts, and the objective keeps it on the step (`evidence`) and on the step's `succeeded` or `approved` line of the trail. A step reads `"verified": true` and `"verification": "verified"` only when it succeeded with evidence; one whose tool reported nothing reads `"verified": false` and `"verification": "nothing_verified"` (it ran, nothing was checked), and the trail says so. A failed run keeps no evidence. An approval step's evidence is the person who approved it.
- A step starts only when every step it waits for has succeeded and been verified. A step behind one that failed is skipped, never run. At most `max_parallel` (1 to 8, default 2) steps of one objective run at once, counted in the database, so a second worker cannot exceed it.
- Each step runs through `Executor.Execute` under the key `aumobj-<objective>-<ref>`. A step dispatched twice, by a retry, a second worker or a restart, gets the executor's stored result and does not run its tool again. A step whose tool is not safe to rerun and was cut off is reported as interrupted; the objective stops there.
- A retryable failure waits (2 s, 4 s, up to 5 min) and tries again, up to the step's `max_attempts` (default 3).
- The worker (`Engine.Run`, started in `main`) resumes objectives after a restart once a task's lease has ended, and asks the database once a minute. An objective waiting only for a person or for a later retry is not touched.
- Steps run as the person who submitted the objective, rechecked against the database on every dispatch: a removed member's objective stops at its next step. Only the person who submitted an objective, or an owner or admin, can see, approve or cancel it; another business gets a 404.
- Tools stay read or draft. An approval step is the person's approval; the engine never confirms a sale itself.


## AI spending caps (#905)

Every model call (command bar, photos, field guide, website helper, and the session planner) passes through `internal/aispend` as SDK middleware. Before a call, its worst-case cost (input size, images at up to 4,784 tokens each, any prompt-cache write premium, `max_tokens` of output, at the model's price) is reserved under one database lock against three caps. The call is refused, and never sent, if any cap would be passed:

| Cap | Default | Setting |
|---|---|---|
| A business, per UTC calendar month, by plan | Free $0.50, Intelligent $15, Specialist $150 | `AI_FREE_MONTHLY_CAP_CENTS`, `AI_INTELLIGENT_MONTHLY_CAP_CENTS`, `AI_SPECIALIST_MONTHLY_CAP_CENTS` |
| The public website helper, per UTC day | $3 | `AI_PUBLIC_DAILY_CAP_CENTS` |
| The whole platform, per UTC day | $50 | `AI_PLATFORM_DAILY_CAP_CENTS` |

`AI_SPEND_KILL=1` stops every model call at once (an emergency stop; it works even without a database). An owner's own cap (`ai_spend_limits`) can only lower the plan's. After the call, the reservation becomes the actual cost from the reported tokens, with cache writes at 1.25x or 2x and every server-side fallback attempt included ([ai-cost-audit.md](ai-cost-audit.md)); a failed call is released; one we stopped waiting for counts at its worst case, since it may still be billed; an unsettled reservation stops counting after 15 minutes.

Prices: `AI_PRICES="model=in:out,prefix*=in:out"`, in cents per million tokens. A model not listed is priced at a deliberately high fallback ($15 in, $75 out per million tokens), so costs are never under-estimated. Set real prices for the models in use. The caps above are placeholders until the founder sets them.

When a business reaches its cap, the command bar says so and does not offer a retry. The website helper falls back to its no-AI answers. Everything done by hand keeps working.

### Platform view: AI spending against plan revenue (#1093)

`/admin/ai-economics` (AumKeeper staff only, read-only) shows the current UTC month from `ai_spend_events`: AI cost per business next to its plan revenue (normalized to a month, as `/admin` prices it), the share of revenue that AI took, and a flag when a paying business reaches 20% (`domain.AICostAlertBasisPoints`, a little under the default $15 Intelligent cap on $69). It also lists cost per workflow (`feature`), cost per call, calls repeated within a minute for the same business and workflow (a sign of the same work being processed again), and cost per model. A model with no price in `AI_PRICES` is named at the top, because its cost is at the fallback price and overstated. Costs count the way the caps count them: settled cost, or a reservation from the last 15 minutes.

## Saved conversations (#903)

`internal/aum/conversation` stores a person's Ask Aum conversations in `aum_conversations` and `aum_conversation_messages`. It is storage only: the Ask Aum handlers do not call it yet. `cmd/myapp/main.go:190` starts only the retention worker, and no handler imports the package.

- A conversation belongs to one person in one business, both taken from the session. Every list, read, append and delete is filtered by both, so another person's id, in the same business or another, is not found and nothing changes. The same person's conversations in their other businesses stay separate.
- Messages carry the business and the person and reference the conversation through both, so the database itself refuses a message filed under someone else's conversation.
- A conversation's rows reference the person's membership: removing the person from the business, deleting the person, or deleting the business deletes their conversations there.
- Limits: titles up to 120 characters (cut), messages 1 to 12,000 characters with the role `user` or `assistant`, 200 messages per conversation, 200 conversations per person per business.
- Retention: `PurgeExpired` removes conversations with no activity for 90 days (`DefaultRetention`), oldest first, in batches of 500. A person can delete one conversation or all of theirs in the business.

## Menus into products (#1103)

Owners and administrators open **Import products** and, under **From a menu**, give a web address, a PDF, or up to 4 photos. A menu kept as Excel or CSV goes to the ordinary file import. `POST /products/import/menu` answers at once with the import's page; the reading runs in the background and must finish within 90 seconds of the tap (`menuBudget`). The log line `menu import … products read in …s` is the measurement of that target.

- **One flow.** What is read becomes a product import (#627): `services/menu_import.go` adds the reading, the owner's corrections and how a menu is stored. Duplicate checks, adding, history and undo are the import's own.
- **Nothing made up.** From a web page, a name, size or description that isn't in the page's text is dropped by Go code (`assistant.CheckMenu`), and so is a price that isn't printed beside its item. Notes name what was left out. A PDF or photo has no text to compare with, so the page tells the owner to check every line. A price that isn't printed is blank, never 0. A menu in another currency gets blank prices; nothing is converted.
- **Nutrition and allergens** are never read, and a description that mentions them is left out. The page says to get them from the brand.
- **Someone else's content.** Pictures are never copied. Descriptions are kept only when the owner ticks that they may use them, which is recorded on the import (`wording_allowed`).
- **For sale only when confirmed.** Menu products are made to order (#1158), so they need no stock count, and carry the specification `Source: Menu`. One with a price is for sale at the counter only if the owner ticked *I've checked the prices and they are right*. Every other one is a draft. Nothing goes on the online store.
- **Web addresses** are fetched by `internal/menufetch`: public addresses on ports 80 and 443 only, checked when connecting and on every redirect, 10 MB and 15 seconds at most. Only the first 120 kB of text is kept, and the work of matching names and prices is bounded whatever the page says.
- **Limits.** Part of Aum (Intelligent or the first month), metered as `menu_import`. One menu at a time per business, 400 products per menu, 20 pages per PDF (where they can be counted). The PDF or photo stays in memory and is never stored.
- **Measuring it.** `ANTHROPIC_API_KEY=… AI_PRICES=… go run ./cmd/menueval cmd/menueval/testdata/*.json` reads the Krispy Krunchy web page, a made-up PDF and a simulated phone photo with the real model, one call each, and prints products and prices right, time, tokens and cost. Add a case for a real photo: a JSON file with `files` and the `items` printed on it. It touches no database.
