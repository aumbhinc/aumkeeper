# AI cost audit (23 Dec 2026)

Issue #1473. Every model call in the code, what bounds its cost, and what was changed. Line numbers are as of this change.

**Production usage was not measured.** This audit did not read the production database, its settings or any invoice. No real model was called. Sizes were measured locally by sending each call to a test server.

## The calls

There are six. `grep -rn "Messages.New"` finds no others.

All use `claude-opus-5-5` unless a setting names another. `ASSISTANT_MODEL` sets it for five calls. `PUBLIC_ASSISTANT_MODEL` sets it for the website helper (`internal/config/assistant.go`).

| Call (feature name) | A person triggers it by | Code | Effort | `max_tokens` | Request size (system / schema), bytes |
|---|---|---|---|---|---|
| Command bar (`command`) | sending a command or invoice text | `internal/assistant/claude.go:59` | low | 4,096 | 3,092 (1,554 / 1,283) |
| Ask and field drafting (`guide`) | asking Aum in a workspace, or "Write it for me" | `internal/assistant/guide.go:21` | not set | 400 | 550 question, 485 draft (428, 363 / none) |
| Invoice photo (`invoice_photo`) | photographing a supplier invoice | `internal/assistant/invoice_photo.go:86` | medium | 8,192 | 2,228 (1,089 / 894) plus the image |
| Product photo (`product_photo`) | "Fill from photo", or the Go online photo step | `internal/assistant/product_photo.go:59` | low | 2,048 | 1,316 (642 / 418) plus the image |
| Website helper (`website_helper`) | asking a question on a public page | `internal/assistant/public.go:154` | low | 1,024 | 12,725 (11,957 / 561) |
| Session planner (`planner`) | starting an Aum session from words | `internal/aum/planner_claude.go:47` | low | 4,096 | 2,844 (1,234 / 534), tool list 970 |

Sizes are the whole request body with a few characters of input and an empty image. The person's words add to them. Signed-in `guide` questions also add the business profile and up to 60 records of up to 300 characters each (`internal/assistant/workspace_context.go`).

## What is in front of each call

| Call | Input bound | Rate limit | Time limit | Answered without a model first |
|---|---|---|---|---|
| Command bar | 500 characters, invoice text 20,000 | 20 a minute per address, shared with the other Aum routes | 20 s (`ASSISTANT_TIMEOUT`) | empty or too long input, wrong role, a plain gross profit question, and a repeated `Idempotency-Key` |
| Guide | 600 characters | 5 a minute per address, 100 a day per business, 500 a day in all | 15 s | no |
| Invoice photo | 5 MB, 8,000 × 8,000 pixels | the shared 20 a minute | 45 s | bad or large file; a repeated `Idempotency-Key` returns the stored result |
| Product photo | the same | the shared 20 a minute; Go online 10 a minute | 35 s; Go online 30 s | the same; Go online also skips a photo already saved from that form |
| Website helper | 300 characters | per address 6 a minute and 40 a day; 2,000 a day in all | 20 s | empty or too long question |
| Planner | 1,000 characters | the shared 20 a minute | 1 minute | not a member, bad job length, a form already sent, and a form still being planned |

Limits are set in `cmd/myapp/main.go`. Signed-in calls also need a plan that includes Aum.

**Retries.** The SDK retries once (`retryOptions`, `internal/assistant/claude.go`; `internal/aum/planner_claude.go`). The five assistant calls skip the retry when the provider asks for a wait past the deadline. Each attempt passes the spending guard again.

**Caps.** Every call passes `internal/aispend`. Defaults, per [assistant.md](assistant.md): Free $0.50 and Intelligent $15 and Specialist $150 per business per month, website helper $3 a day, platform $50 a day. `AI_SPEND_KILL=1` stops all calls.

## Worst case held against the cap

Before a call, the guard reserves its input (about 3 bytes a token, 4,784 tokens an image) and its full `max_tokens`. The call is refused if that does not fit under the cap. The reservation becomes the real cost afterwards, which is normally much lower.

A model with no price in `AI_PRICES` is priced at $15 in and $75 out per million tokens. No price is set in `fly.toml`. Whether one is set as a production secret was not checked. The [list price of Claude Opus 5.5](https://platform.claude.com/docs/en/about-claude/pricing) is $4 and $20.

| Call, smallest input | Reserved at the fallback price | Reserved at list price |
|---|---|---|
| Command bar | 32 cents | 9 cents |
| Guide | 3 cents | 1 cent |
| Invoice photo | 70 cents | 19 cents |
| Product photo | 23 cents | 6 cents |
| Website helper | 16 cents | 4 cents |
| Planner | 32 cents | 9 cents |

So at the fallback price an invoice photo never fits under a $0.50 cap. That was already true before this change (it reserved 64 cents).

## Changed in this audit

1. **Cache writes were priced as plain input.** They cost [1.25 times as much for 5 minutes and 2 times for 1 hour](https://platform.claude.com/docs/en/build-with-claude/prompt-caching). The settled cost and the reservation now include this. Only the website helper asks for caching. Cache reads are still priced as plain input, which overstates them.
2. **Declined attempts were left out.** The command bar, website helper and planner let the provider retry a safety decline on another model. The top-level token counts cover [only the attempt that answered](https://platform.claude.com/docs/de/build-with-claude/refusals-and-fallback/server-side-fallback/pricing). The guard now adds every attempt at its own model's price. Some declines are not billed; those are counted anyway.
3. **An image was reserved at 1,600 tokens.** High-resolution models bill [up to 4,784](https://platform.claude.com/docs/en/build-with-claude/vision). This makes the caps refuse photos sooner, by up to 3,184 tokens each.
4. **"What was my gross profit today?" paid for a model call.** It is the app's own suggestion. A whole command that asks for gross profit today, yesterday, this week, this month or last month is now answered from the records, with the same role check. Any other wording goes to the model.
5. **A session form sent again asked the planner again.** Nothing could be started with a used key, so the model is no longer asked.
6. **A command sent twice with one `Idempotency-Key` asked the model twice** (#1577), because the key was checked only by the tool that runs after the model. The command bar now claims the key before asking, on the executor's own record (`aum_executions`, `internal/aum/once.go`), and keeps the router's answer there. No migration. A second request while the first is working is told to try again shortly, without a model call; a later one gets the stored answer. An error or refusal is not kept, so the same key asks again. A run cut off by a crash can be taken over after 30 seconds (the 20 s model limit plus 10). The record is per business, person and key.
7. **The page sent no key.** `assistant.js` now sends a new one with every Send, and the same one with **Try again**.
8. **A session form sent twice at once asked the planner twice** (#1577). The second now sees the first's claim and is told the job is still being planned. The claim lasts at most one minute, which now also limits the planner call.

To keep an answer that is paid for, neither call is cancelled when the browser goes away; the time limits above still apply.

## Checked and left alone

- **`max_tokens`.** Not lowered. The limit includes any thinking the model does, which was not measured. A lower limit could cut a real answer off, and a cut-off answer is paid for and thrown away.
- **Prompt caching.** The website helper already caches, and its prompt is far over the [512-token minimum](https://platform.claude.com/docs/en/build-with-claude/prompt-caching) for Claude Opus 5.5. It was not added elsewhere. The other system prompts are 1,554 bytes or less, likely under 512 tokens (not counted with a tokenizer). The command bar's prompt and schema together (2.8 KB) may pass it, but a cache write costs more than plain input and pays off only if another call follows within 5 minutes. Traffic is not known.
- **Whether the website helper's cache pays.** At list price it saves money only if more than about 1 question in 5 finds the cache warm. The spend table does not record cache tokens, so this cannot be read from it today.
- **Double taps.** The command bar, photo buttons and Go online form block a second tap in the browser. There is no answer cache across keys: the same words with a new key get a fresh answer.
- **The floating Aum button and the photo buttons** send no key. The floating button clears its box on send and has no retry, so a key would not be reused. A photo tried again is a new model call.
- **A command with no key** (another client) is not claimed: each one asks the model.
- **Slow answers may not reach the browser.** The server's write timeout is 10 seconds (`cmd/myapp/deadline.go`) and only uploads extend it, while the command bar allows the model 20. Read from the code, not observed in production. **Try again** now gets the stored answer without paying again, but the timeout itself is unchanged.
- **Cancelled and timed-out calls** are released although they may be billed. Open pull requests #1442 and #1404 change this.
- **Guide effort.** It is the only call with no effort setting, and its limit is 400 tokens. If the model thinks by default, thinking could use much of that. Not verified; it needs a real call to check.

## Founder decisions

1. **Set real prices in `AI_PRICES`?** Until then caps count about 3.75 times the list price of the default model. Setting them lets more calls through each cap, so it is your choice. Evidence that settles it: the model names in `ai_spend_events` and one month's provider invoice compared with `/admin/ai-economics`.
2. **A cheaper model for the website helper?** Claude Haiku 5.5 [lists at $0.10 and $0.50](https://platform.claude.com/docs/en/about-claude/pricing). Price alone does not show the answers stay right. Evidence that settles it: the same set of real visitor questions answered by both models and compared against the fact sheet. Test first that the request is accepted: it sends a server-side fallback option whose [supported models](https://platform.claude.com/docs/de/build-with-claude/refusals-and-fallback/server-side-fallback) do not include Haiku 5.5.

No model change is recommended for any other call. There is no evidence either way.
