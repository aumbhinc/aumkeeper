-- Read-only preview of what ending early access changes (#145).
--
-- Purpose: before the founder turns early access off, show where every
-- business lands at that moment and how many trial emails start going out.
-- It changes nothing.
--
-- Read-only: the whole script runs inside BEGIN TRANSACTION READ ONLY and
-- ends with ROLLBACK, uses only SELECT, stops at the first error and gives
-- up on any statement after 15 seconds. The test db/activation_preview_test.go
-- checks this on every CI run.
--
-- Counts only: four rows of numbers. No business is named and no email
-- address is shown.
--
-- The application decides entitlements in internal/domain/entitlement.go
-- (Entitle), trial emails in internal/repository/trial_email_repo.go and
-- the pricing notice in internal/repository/pricing_notice_repo.go.
-- These queries follow the same rules; where they differ, the code wins.
-- One known difference: an in-person plan past its paid days and grace is
-- counted here as paid, so it is also counted on its own in query 1.
-- Use: docs/commercial-activation.md, "Before the switch".
\set ON_ERROR_STOP on

BEGIN TRANSACTION READ ONLY;
SET LOCAL statement_timeout = '15s';

SELECT count(*) AS total_businesses,
       count(*) FILTER (WHERE b.paid) AS on_a_paid_plan,
       count(*) FILTER (WHERE b.paid AND b.in_person_lapsed) AS of_those_in_person_past_grace,
       count(*) FILTER (WHERE NOT b.paid AND b.intro) AS in_complimentary_month,
       count(*) FILTER (WHERE NOT b.paid AND NOT b.intro) AS on_free
FROM (
    SELECT w.id,
           COALESCE(s.plan IN ('standard', 'intelligent', 'specialist')
                    AND (s.status IN ('active', 'past_due')
                         OR (s.status = 'trialing' AND s.trial_ends_at > NOW())), false) AS paid,
           COALESCE(s.payment_method = 'in_person' AND s.paid_through IS NOT NULL
                    AND s.paid_through + 14 < CURRENT_DATE, false) AS in_person_lapsed,
           EXISTS (SELECT 1 FROM entitlement_grants g
                   WHERE g.workspace_id = w.id AND g.kind = 'intelligent_intro'
                     AND g.starts_at <= NOW() AND g.ends_at > NOW()) AS intro
    FROM workspaces w
    LEFT JOIN subscriptions s ON s.workspace_id = w.id
) b;

SELECT count(*) FILTER (WHERE sub.trial_ends_at > NOW()) AS trial_ending_emails,
       count(*) FILTER (WHERE sub.trial_ends_at <= NOW()) AS trial_ended_emails
FROM workspaces w
JOIN subscriptions sub ON sub.workspace_id = w.id
JOIN users u ON u.id = w.created_by
WHERE sub.status = 'trialing'
  AND sub.stripe_subscription_id IS NULL
  AND sub.trial_ends_at > NOW() - INTERVAL '7 days'
  AND sub.trial_ends_at <= NOW() + INTERVAL '3 days'
  AND u.email <> ''
  AND NOT EXISTS (SELECT 1 FROM plan_orders o
                  WHERE o.workspace_id = w.id AND o.status IN ('pending', 'activated'))
  AND NOT EXISTS (SELECT 1 FROM trial_emails t
                  WHERE t.workspace_id = w.id
                    AND t.kind = CASE WHEN sub.trial_ends_at > NOW() THEN 'trial_ending' ELSE 'trial_ended' END);

SELECT count(*) FILTER (WHERE o.status = 'pending') AS orders_waiting_for_payment,
       count(*) FILTER (WHERE o.status = 'activated') AS orders_activated
FROM plan_orders o;

-- The notice before pricing starts (#1086), sent from /admin/billing.
-- Needs migration 202612181326_pricing_notices.
SELECT count(*) FILTER (WHERE b.sent) AS pricing_notice_sent,
       count(*) FILTER (WHERE NOT b.sent AND b.has_email) AS pricing_notice_still_owed,
       count(*) FILTER (WHERE NOT b.sent AND b.has_email AND b.failed) AS of_those_failed_before,
       count(*) FILTER (WHERE NOT b.sent AND NOT b.has_email) AS pricing_notice_no_address
FROM (
    SELECT EXISTS (SELECT 1 FROM pricing_notices n WHERE n.workspace_id = w.id AND n.status IN ('sending', 'sent')) AS sent,
           EXISTS (SELECT 1 FROM pricing_notices n WHERE n.workspace_id = w.id AND n.status = 'failed') AS failed,
           COALESCE(u.email <> '', false) AS has_email
    FROM workspaces w
    LEFT JOIN users u ON u.id = w.created_by
) b;

ROLLBACK;
