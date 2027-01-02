-- A number the person counting was not sure of (#458). The count can't be
-- posted until it is counted again or left out. In an area, the line says so
-- when any of its areas does.
ALTER TABLE stock_count_lines ADD COLUMN IF NOT EXISTS unsure BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE stock_count_area_lines ADD COLUMN IF NOT EXISTS unsure BOOLEAN NOT NULL DEFAULT false;
