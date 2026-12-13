-- Main is the product total less the quantities at named locations.
-- Existing products therefore start entirely at Main, without a backfill.
CREATE TABLE stock_locations (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    name TEXT NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 80 AND lower(btrim(name)) <> 'main'),
    UNIQUE (workspace_id,id)
);
CREATE UNIQUE INDEX stock_location_name ON stock_locations(workspace_id,lower(name));
CREATE UNIQUE INDEX products_location_key ON products(workspace_id,id);

CREATE TABLE location_stock (
    workspace_id BIGINT NOT NULL,
    product_id BIGINT NOT NULL,
    location_id BIGINT NOT NULL,
    quantity INTEGER NOT NULL CHECK (quantity >= 0),
    PRIMARY KEY (workspace_id,product_id,location_id),
    FOREIGN KEY (workspace_id,product_id) REFERENCES products(workspace_id,id) ON DELETE CASCADE,
    FOREIGN KEY (workspace_id,location_id) REFERENCES stock_locations(workspace_id,id) ON DELETE CASCADE
);

-- Even older application instances can sell from the workspace-wide pool.
-- The product update holds the same lock as a manual transfer.
CREATE FUNCTION reconcile_location_stock() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    needed BIGINT;
    bin RECORD;
    taken INTEGER;
BEGIN
    SELECT sum(quantity) - NEW.stock_quantity INTO needed
      FROM location_stock WHERE workspace_id=NEW.workspace_id AND product_id=NEW.id;
    IF needed IS NULL OR needed <= 0 THEN RETURN NEW; END IF;
    FOR bin IN SELECT s.location_id,s.quantity,l.name
        FROM location_stock s JOIN stock_locations l
          ON l.workspace_id=s.workspace_id AND l.id=s.location_id
        WHERE s.workspace_id=NEW.workspace_id AND s.product_id=NEW.id AND s.quantity>0
        ORDER BY s.location_id
    LOOP
        taken := least(needed,bin.quantity);
        UPDATE location_stock SET quantity=quantity-taken
         WHERE workspace_id=NEW.workspace_id AND product_id=NEW.id AND location_id=bin.location_id;
        INSERT INTO product_events(workspace_id,product_id,summary)
        VALUES(NEW.workspace_id,NEW.id,format('Automatic stock withdrawal · %s from %s',taken,bin.name));
        needed := needed-taken;
        EXIT WHEN needed=0;
    END LOOP;
    RETURN NEW;
END;
$$;
CREATE TRIGGER reconcile_stock_locations AFTER UPDATE OF stock_quantity ON products
    FOR EACH ROW WHEN (NEW.stock_quantity < OLD.stock_quantity)
    EXECUTE FUNCTION reconcile_location_stock();
