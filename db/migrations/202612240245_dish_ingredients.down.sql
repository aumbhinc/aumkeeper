-- Do not run this once a dish with ingredients has sold: a later void could
-- no longer put its ingredients and their cost back.
ALTER TABLE order_items DROP COLUMN IF EXISTS ingredient_estimate_cents;
ALTER TABLE order_items DROP COLUMN IF EXISTS ingredient_cost_cents;
DROP TABLE IF EXISTS order_item_ingredients;
DROP TABLE IF EXISTS dish_ingredients;
