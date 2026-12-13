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
| `invoice_draft` | supplier invoice lines (description, quantity, unit cost) | `invoice` |
| `profit_query` | a shop-local `[from, to)` range for a gross profit question (no figures) | `profit` |
| `profit_answer` | the same, answered from the dashboard's own profit calculation: net sales, cost, gross profit and margin, with links to the report, the sales CSV and the ledger for those days | `profit` |
| `clarify` | something is missing or ambiguous; `message` is the question | |
| `unsupported` | not something the assistant does | |
| `denied` (HTTP 403) | the role may not do this | |
| `error` | `retry: true` means sending the same command again may work | |

## On the dashboard

The Ask Aum card (`partials/assistant_bar.html`, `static/js/assistant.js`) sits under the greeting when the assistant is on. Typing works everywhere; **Speak** appears only where the browser offers dictation. Dictated words go into the text box and are never sent until Send (or Enter) is pressed, so they can be corrected first. If the microphone is blocked or missing, the bar says so and typing keeps working. Errors keep the words in the box and offer **Try again**. Example buttons fill the box without sending. Staff see only the sale example.

Profit answers never guess. With any sale or return missing a cost there is no gross profit figure, only the count of records to fix; with no sales the margin is left out. Every answer says gross profit is not net income.

## Reviewing and recording a sale (#569, #567)

A sale draft is saved (`assistant_drafts`) and shown as a review card: each product with its current price and stock before → after, a "Paid by" choice, and the server's totals. Changing a quantity or the payment turns Confirm off until **Update totals** reprices it on the server; each edit bumps the draft's version, so an old preview can't be confirmed. **Cancel draft** changes no business records.

**Record sale** places the sale through `OrderService.CreateSale`, the same path as the order page, using the draft's one-time order key:

- The draft is locked (`posting`) first, so it can't be edited mid-confirmation. A confirmation interrupted after that resumes safely.
- Repeated or simultaneous confirmations return the same order; only one is ever placed.
- If prices or stock changed, nothing is placed: the card shows the new figures and the draft stays open.
- The order's creator is the signed-in user; the draft records who confirmed it, when, and the order it placed.

Endpoints (session workspace only): `GET /assistant/drafts/{id}`, `POST /assistant/drafts/{id}` (edit), `POST /assistant/drafts/{id}/cancel`, `POST /assistant/drafts/{id}/confirm`, each with the draft's `version`.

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
| `ANTHROPIC_API_KEY` | unset | Claude API key from the Anthropic Console (pay-per-use). The route is not registered without it. Set with `fly secrets set`. |
| `ASSISTANT_MODEL` | `claude-opus-5-5` | Claude model ID. |

Requests use low effort, a 20-second limit, and Anthropic's server-side refusal fallback.

## Not yet

- Per-business usage metering and limits for billing.
- Photo entry (#566); supplier invoice drafts and restock posting (#572); customer matching and split payments (#571).

## One helper, two places

There is one helper, **Ask Aum**, in two forms. They don't compete:

- **On the dashboard**, the Ask Aum card under the greeting is where an owner asks questions or tells Aum to do something (record a sale, draft a delivery, check profit). It also holds the instant answers that need no model (sales today, gross profit, collections) and the link to the practice shop. The simpler local-only Ask Aum card shows instead when the AI card is off.
- **Everywhere else**, the floating ✦ Ask Aum button gives help on the page and on any field. It sits just above the feedback button: it measures where that button is, because some pages move it.

The separate public **Ask** button and `POST /assistant/ask` (tracking #595) were removed so visitors see only one helper. What they did now runs inside Ask Aum (next section).

## Ask Aum launcher

Full HTML pages rendered through the shared renderer load the floating guide. Storefront and checkout templates load a local shopping guide. The launcher switches to field help on focus. Add `data-no-assistant` to a control or an ancestor to exclude it. Passwords, hidden inputs and recognized sensitive fields are excluded. Select menus get guidance only. Field edits require a separate review and apply step. Applying dispatches an input event, so normal page validation and any existing input handlers still run.

Local help, dashboard summaries and the practice shop work without a model. Only owners and admins can open `/assistant/practice/`. Its stock and money values exist in the browser tab until reload. Test invoice images are resized by the browser and processed by Tesseract on the server. The Docker image includes English OCR. Use synthetic data.

### Optional Claude guide

Leave `ENABLE_AUM_GUIDE` unset for local help. When both `ENABLE_AUM_GUIDE=1` and `ANTHROPIC_API_KEY` are set, the public guide endpoint accepts up to 600 characters per question. The guide uses the existing ASSISTANT_MODEL setting. Each explicit Ask Claude request sends only the question and a draft flag to the server. There is no conversation history, page content or automatic field upload. Plain questions are answered from the public fact sheet (`handlers.PublicFacts`, built from the same feature, industry and plan data as the public pages, so they can't drift apart), with links limited to public pages (`handlers.PublicPages`); see `assistant.FactGuide`. Draft requests go to the field-draft prompt. Neither has business tools. Do not enter private data. Replies are plain text. Start with “Draft” while editing a supported field to request an editable value.

Enabling this public endpoint incurs provider costs. Limits are five requests per address per minute and 500 per 24-hour window across the rate limiter store. The existing workspace command endpoint has separate activation rules. The practice shop, store PIN sessions marked as store accounts and commerce templates use local help only.

Run `python examples/ask-aum/check_guide.py` with Playwright and Chromium to test the launcher with intercepted network calls.
