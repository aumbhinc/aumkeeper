-- Operation Aum Global (#1530): a business with prices in one currency can
-- move to another when its owner enters every price again. The rule stays in
-- the database and stays strict: the currency changes only while no amount
-- above zero exists, so repricing has to clear every old number first, in the
-- same transaction. Before this, a product with no price at all also counted.
CREATE OR REPLACE FUNCTION workspace_has_amounts(ws BIGINT) RETURNS boolean
LANGUAGE sql VOLATILE AS $$
    SELECT EXISTS (SELECT 1 FROM products WHERE workspace_id = ws
                  AND (price <> 0 OR cost <> 0 OR online_price <> 0 OR wholesale_price <> 0))
        OR EXISTS (SELECT 1 FROM product_packs WHERE workspace_id = ws AND (price <> 0 OR wholesale_price <> 0))
        OR EXISTS (SELECT 1 FROM price_tiers WHERE workspace_id = ws AND price <> 0)
        OR EXISTS (SELECT 1 FROM prospect_menu_items WHERE workspace_id = ws AND historical_price_cents IS NOT NULL)
        OR EXISTS (SELECT 1 FROM orders WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM parked_sales WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM invoices WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM invoice_payments WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM ledger_entries WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM accounting_journals WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM accounting_opening_drafts WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM purchase_orders WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM purchase_order_bills WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM stock_receipts WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM payroll_runs WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM staff WHERE workspace_id = ws AND wage <> 0)
        OR EXISTS (SELECT 1 FROM cash_drawer_days WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM cash_drawer_movements WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM bank_deposits WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM processor_settlements WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM pricing_checks WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM workspace_targets WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM workspace_target_changes WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM delegation_policies WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM delegation_decisions WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM delegation_spend WHERE workspace_id = ws)
        OR EXISTS (SELECT 1 FROM startup_plans WHERE workspace_id = ws)
$$;
