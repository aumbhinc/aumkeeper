# Audit #545: plan assumptions into tasks, budgets and owner decisions

Trace of the current build (main at e7ae4a2). All records are synthetic; tests run against CI's disposable Postgres. The "planning exercise" in this build is the startup plan (`internal/repository/startup_plan.go`): draft, owner approval, execution into tasks.

## Acceptance criteria

| # | Criterion | Status | Evidence |
|---|---|---|---|
| 1a | Target with baseline, period, owner and budget | Missing | No target, KPI or budget tables. #465 (targets), #461 (project budget). |
| 1b | Generate a task; rerunning planning does not duplicate work | Supported (plan to tasks) | `TestAudit545StartupPlanRerunDoesNotDuplicateTasks`: executes once, reruns and re-approvals return `ErrNotFound`, non-owner and other-store calls create nothing. Recommendation refresh: `TestAudit545RecommendationRerunKeepsOwnerDecision` (also `TestOwnerDecisionTenantIsolation`). |
| 1c | Rerunning does not overwrite approved targets | Partial | Targets do not exist. The equivalent holds for approved plans (approval record is not overwritten, executed plans cannot be re-approved) and approved owner decisions (not changed by refresh), both in the tests above. |
| 2a | Assign, execute, verify, close a task | Supported | `TaskRepository`/`TaskService` (`SetStatus`, `Check`, `Cancel`); exercised in `TestAudit545TaskProgressDoesNotChangeFinancials`. |
| 2b | Overdue, rejected, reopened work | Supported | Same test: overdue count from `Counts`, rejection with note back to in progress, reopen after done, cancel then reopen. |
| 2c | Actual spending separate from budget and projected gains | Missing | No budget, expense tagging or projection. #461 (budget vs actual), #466 (projections). |
| 3a | Dashboard variance traces to source transactions | Partial | No targets, so no variance. The executive report traces to source: report sales equal the sum over fulfilled orders, split periods add up (`TestAudit545TaskProgressDoesNotChangeFinancials`; `TestExecutiveReportIntegration`). #464 and #465 add the target side. |
| 3b | Completing a task alone cannot manufacture revenue | Supported | Same test: after every task transition the order, invoice, payment, ledger and accounting journal counts and totals and the executive report are unchanged. No code path links tasks to money. |
| 3c | Owner reviews an exception and assigns follow-up | Partial | Owners approve or reject recommendations with a reason and an audit row (`OwnerDecisionRepository`); approving does not create follow-up work. New issue #813. |
| 4a | Capture expected vs observed, build revision, sanitized evidence | Partial | This document and the tests. #145 for the release suite. |
| 4b | Repeatable regression check | Supported for existing parts | The three `TestAudit545...` tests run in CI. |

## $1,000 target / $750 actual check

There is no target to compare against, so 75% attainment and the $250 gap cannot be produced by the product (missing, #465). The test fixes the actual side: two sales of $750 and $250 on one basis give report sales of $750, $250 and $1,000 for the matching periods. Zero target is untestable until targets exist. An empty period reports zeros without error. A changed reporting period changes only the window, never stored figures.

## Defects found

None in existing financial code.

## Gap issues

- #465 targets and KPIs (existing): 1a, 1c, 3a.
- #461 projects with budget and budget vs actual (existing): 2c.
- #464 executive view of actuals, targets and exceptions (existing): 3a.
- #466 startup costs and projections (existing): 2c.
- #454 guided planning frameworks (existing): plan source.
- #813 plan-linked tasks and follow-up from an owner decision (new): 3c, and task-to-plan traceability.
- #145 release regression suite (existing): 4a.
