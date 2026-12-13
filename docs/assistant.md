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
| `profit_query` | a shop-local `[from, to)` range for a gross profit question | `profit` |
| `clarify` | something is missing or ambiguous; `message` is the question | |
| `unsupported` | not something the assistant does | |
| `denied` (HTTP 403) | the role may not do this | |
| `error` | `retry: true` means sending the same command again may work | |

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
- The command bar UI and dictation (#570), draft review (#569), posting (#567), profit answers (#568).

## Ask Aum launcher

Full HTML pages rendered through the shared renderer load the floating guide. Storefront and checkout templates load a local shopping guide. The launcher switches to field help on focus. Add `data-no-assistant` to a control or an ancestor to exclude it. Passwords, hidden inputs and recognized sensitive fields are excluded. Select menus get guidance only. Field edits require a separate review and apply step. Applying dispatches an input event, so normal page validation and any existing input handlers still run.

Local help, dashboard summaries and the practice shop work without a model. Only owners and admins can open `/assistant/practice/`. Its stock and money values exist in the browser tab until reload. Test invoice images are resized by the browser and processed by Tesseract on the server. The Docker image includes English OCR. Use synthetic data.

### Optional Claude guide

Leave `ENABLE_AUM_GUIDE` unset for local help. When both `ENABLE_AUM_GUIDE=1` and `ANTHROPIC_API_KEY` are set, the public guide endpoint accepts up to 600 characters per question. The guide uses the existing ASSISTANT_MODEL setting. Each explicit Ask Claude request sends only the question and a draft flag to the server. There is no conversation history, page content or automatic field upload. The server passes the question to Claude with a fixed instruction and has no business tools. Do not enter private data. Replies are plain text. Start with “Draft” while editing a supported field to request an editable value.

Enabling this public endpoint incurs provider costs. Limits are five requests per address per minute and 500 per 24-hour window across the rate limiter store. The existing workspace command endpoint has separate activation rules. The practice shop, store PIN sessions marked as store accounts and commerce templates use local help only.

Run `python examples/ask-aum/check_guide.py` with Playwright and Chromium to test the launcher with intercepted network calls.
