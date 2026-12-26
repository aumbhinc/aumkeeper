-- Refuses to drop what customers chose on past orders: once any line has a
-- choice, fix forward instead (docs/migrations.md).
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM order_item_choices) THEN
        RAISE EXCEPTION 'order_item_choices holds sold choices; fix forward instead of rolling back';
    END IF;
END $$;
DROP TABLE IF EXISTS order_item_choices;
DROP TABLE IF EXISTS product_choices;
DROP TABLE IF EXISTS product_choice_groups;
