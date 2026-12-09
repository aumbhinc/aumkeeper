DO $$
DECLARE t TEXT;
BEGIN
    IF EXISTS (SELECT 1 FROM audit_events) THEN
        RAISE EXCEPTION 'Audit history already exists. Retain the schema when rolling back the application.';
    END IF;
    FOREACH t IN ARRAY ARRAY['staff', 'invoices', 'invoice_payments', 'sale_reversals', 'task_reviews',
                            'workspace_members', 'invitations', 'subscriptions', 'plan_orders']
    LOOP
        EXECUTE format('DROP TRIGGER IF EXISTS capture_audit_event ON %I', t);
    END LOOP;
END $$;
DROP TABLE IF EXISTS audit_events;
DROP FUNCTION IF EXISTS preserve_audit_event();
DROP FUNCTION IF EXISTS capture_audit_event();
