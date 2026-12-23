# Unified Aum intelligence

Status: proposed design, not runtime implementation. Extends docs/assistant.md and existing Ask Aum (#604), command router (#593), approval (#567), pilot (#573), and financial intelligence (#589). Do not duplicate assistants or expand the commercial feature freeze without owner approval.

## Contract
One contextual assistant across public and authenticated pages. Public context is public-only; authenticated actor, tenant and role are derived from session. Page context is a hint, never authorization. AI recommends; owner approves important decisions; deterministic services execute. No direct model database writes. No hard-coded pilot tenant.

## Request pipeline
Authenticate and authorize before private reads; reserve tenant budget atomically before provider calls; retrieve minimal authorized context; interpret using structured schema; validate server-side; return cited read-only answer or editable draft; reauthorize and bind approval to exact draft; execute idempotently in existing transaction service; record audit and outcomes. Provider failure leaves ordinary workflows usable. Public requests have separate abuse limits and no private context.

## Work packages
1. Metering: persistent tenant/month usage and request reservation IDs, concurrency-safe conditional reservation, bounded output and timeouts, reconcile actual usage, conservative handling of unknown provider outcomes, no raw prompts in ledger. Configurable budget, no billing dependency. Test concurrent requests, retry, rollover, tenant separation and provider failure.
2. Financial answers: deterministic queries for net sales, collections, tax, COGS and gross profit; link authorized records and period; missing cost is unavailable, never zero. Test against #230 fixtures and cross-tenant denial.
3. UX: reuse Ask Aum, contextual suggestions, accessible keyboard and mobile interactions, visible source and approval states, no duplicate entry points. Validate route/device/role matrix under #573 and #147.
4. Recommendations: deterministic triggers for margin, slow stock and overdue invoices; evidence, assumptions, estimated benefit and risk. Reuse owner decision engine. No automatic price or money changes.
5. Outcomes: record approval/rejection, execution ID, baseline, measurement window and observed outcome; distinguish estimate from actual, avoid causal claims without evidence.

## Release gates
P0: tenant isolation, prompt injection, budget concurrency, financial accuracy, provider fallback, approval replay, CI and PostgreSQL regression evidence. P1 recommendations/outcomes only after launch freeze approval. Stripe remains deferred. Merging and deployment follow the merge authority in AGENTS.md; owner approval is still needed for the scope decisions named above. No live customer data in tests.
