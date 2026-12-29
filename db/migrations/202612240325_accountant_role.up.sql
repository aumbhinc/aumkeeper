-- An owner can invite an outside accountant (#1537). workspace_members.role
-- has no list of allowed values, so only invitations needs a wider one.
-- Every existing row satisfies the old, narrower check, and the table is
-- small, so the new one is checked at once.
ALTER TABLE invitations DROP CONSTRAINT IF EXISTS invitations_role_check;
ALTER TABLE invitations ADD CONSTRAINT invitations_role_check CHECK (role IN ('admin', 'member', 'accountant'));

-- The audit history names what changed, not the value, so an accountant would
-- read like any other role. The two subjects below say it was an accountant:
-- invited, joined, removed, or given or taken from that role. The rest of the
-- function is as in 000048.
CREATE OR REPLACE FUNCTION capture_audit_event() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    entry RECORD;
    ws BIGINT;
    target BIGINT;
    kind TEXT;
    names TEXT[];
    values_before TEXT[];
    values_after TEXT[];
    field_values TEXT[];
    changed TEXT[];
    actor_id BIGINT;
    actor TEXT;
BEGIN
    FOR side IN 1..2 LOOP
        IF side = 1 THEN
            IF TG_OP = 'INSERT' THEN CONTINUE; END IF;
            entry := OLD;
        ELSE
            IF TG_OP = 'DELETE' THEN CONTINUE; END IF;
            entry := NEW;
        END IF;
        IF TG_TABLE_NAME = 'sale_reversals' THEN
            SELECT workspace_id INTO ws FROM orders WHERE id = entry.order_id;
            IF ws IS NULL THEN RETURN OLD; END IF;
        ELSE
            ws := entry.workspace_id;
        END IF;
        CASE TG_TABLE_NAME
        WHEN 'staff' THEN
            kind := 'wages';
            target := entry.id;
            names := ARRAY['wage', 'pay frequency'];
            field_values := ARRAY[entry.wage::text, entry.payment_frequency];
        WHEN 'invoices' THEN
            kind := 'invoice';
            target := entry.id;
            names := ARRAY['status', 'amount', 'amount paid', 'issue date', 'due date'];
            field_values := ARRAY[entry.status, entry.amount::text, entry.amount_paid::text, entry.issue_date::text, entry.due_date::text];
        WHEN 'invoice_payments' THEN
            kind := 'invoice payment';
            target := entry.invoice_id;
            names := ARRAY['amount', 'method', 'payment date'];
            field_values := ARRAY[entry.amount::text, entry.method, entry.paid_on::text];
        WHEN 'sale_reversals' THEN
            kind := 'sale reversal';
            target := entry.order_id;
            names := ARRAY['kind', 'net amount', 'tax'];
            field_values := ARRAY[entry.kind, entry.net_cents::text, entry.tax_cents::text];
        WHEN 'task_reviews' THEN
            kind := 'rating';
            target := entry.id;
            names := ARRAY['completion', 'quality', 'timeliness', 'consistency', 'training', 'overall', 'comment', 'manager rating'];
            field_values := ARRAY[entry.completion::text, entry.quality::text, entry.timeliness::text,
                                  entry.consistency::text, entry.training::text, entry.overall::text, entry.comment, entry.by_manager::text];
        WHEN 'invitations' THEN
            kind := CASE WHEN entry.role = 'accountant' OR kind = 'accountant invitation' THEN 'accountant invitation' ELSE 'role invitation' END;
            target := entry.id;
            names := ARRAY['role', 'accepted date'];
            field_values := ARRAY[entry.role, entry.accepted_at::text];
        WHEN 'workspace_members' THEN
            kind := CASE WHEN entry.role = 'accountant' OR kind = 'accountant role' THEN 'accountant role' ELSE 'role' END;
            target := entry.user_id;
            names := ARRAY['role'];
            field_values := ARRAY[entry.role];
        WHEN 'subscriptions' THEN
            kind := 'billing subscription';
            target := ws;
            names := ARRAY['status', 'plan', 'locations', 'payment method', 'paid through', 'trial end',
                           'processor customer', 'processor subscription', 'billing interval', 'unit price'];
            field_values := ARRAY[entry.status, entry.plan, entry.locations::text, entry.payment_method,
                                  entry.paid_through::text, entry.trial_ends_at::text,
                                  entry.stripe_customer_id, entry.stripe_subscription_id, entry.billing_interval, entry.unit_price_cents::text];
        WHEN 'plan_orders' THEN
            kind := 'billing order';
            target := entry.id;
            names := ARRAY['status', 'plan', 'locations', 'months paid', 'weeks paid', 'billing interval', 'unit price'];
            field_values := ARRAY[entry.status, entry.plan, entry.locations::text, entry.months_paid::text,
                                  entry.weeks_paid::text, entry.billing_interval, entry.unit_price_cents::text];
        ELSE
            RAISE EXCEPTION 'Unsupported audit event table';
        END CASE;
        IF side = 1 THEN values_before := field_values; ELSE values_after := field_values; END IF;
    END LOOP;
    -- The existing authorized workspace deletion clears its audit history.
    IF current_setting('aumkeeper.delete_workspace', true) = ws::text THEN
        IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
        RETURN NEW;
    END IF;
    IF TG_OP = 'UPDATE' THEN
        SELECT ARRAY(SELECT names[i] FROM generate_subscripts(names, 1) AS i
                     WHERE values_before[i] IS DISTINCT FROM values_after[i]) INTO changed;
        IF cardinality(changed) = 0 THEN RETURN NEW; END IF;
    ELSE
        changed := names;
    END IF;

    actor_id := NULLIF(current_setting('aumkeeper.audit_actor_id', true), '')::bigint;
    IF actor_id IS NOT NULL THEN
        SELECT email INTO actor FROM users WHERE id = actor_id;
    END IF;
    IF actor IS NULL THEN
        actor := CASE current_setting('aumkeeper.audit_source', true)
            WHEN 'stripe' THEN 'Stripe'
            ELSE 'System'
        END;
    END IF;
    INSERT INTO audit_events (workspace_id, actor_user_id, actor_label, subject, subject_id, action, fields)
    VALUES (ws, actor_id, actor, kind, target, lower(TG_OP), changed);
    IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
    RETURN NEW;
END $$;
