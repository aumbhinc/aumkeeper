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

The "Ask or tell AumKeeper" bar (`partials/assistant_bar.html`, `static/js/assistant.js`) sits under the greeting when the assistant is on. Typing works everywhere; **Speak** appears only where the browser offers dictation. Dictated words go into the text box and are never sent until Send (or Enter) is pressed, so they can be corrected first. If the microphone is blocked or missing, the bar says so and typing keeps working. Errors keep the words in the box and offer **Try again**. Example buttons fill the box without sending. Staff see only the sale example.

Profit answers never guess. With any sale or return missing a cost there is no gross profit figure, only the count of records to fix; with no sales the margin is left out. Every answer says gross profit is not net income.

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
- Photo entry (#566), draft review (#569) and posting (#567).
