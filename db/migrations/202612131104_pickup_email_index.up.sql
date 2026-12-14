-- Checkout counts recent orders per email address across stores (#552).
CREATE INDEX IF NOT EXISTS idx_pickup_workflows_email ON pickup_workflows (lower(checkout_email));
