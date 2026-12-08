-- Operator-controlled product image order.
-- Product images used to be listed by created_at only, so an operator could not
-- choose which screenshot leads the public detail page. sort_order is dense per
-- (tenant_id, product_id): 0 is the first image. Existing rows are backfilled
-- from the historical display order so no installation changes appearance on
-- upgrade, and the new index keeps the ordered list cheap.

ALTER TABLE product_images ADD COLUMN IF NOT EXISTS sort_order INTEGER NOT NULL DEFAULT 0;

WITH ranked AS (
    SELECT id, ROW_NUMBER() OVER (PARTITION BY product_id ORDER BY created_at, id) - 1 AS position
    FROM product_images
)
UPDATE product_images AS pi
SET sort_order = ranked.position
FROM ranked
WHERE pi.id = ranked.id;

CREATE INDEX IF NOT EXISTS product_images_tenant_product_sort_idx
    ON product_images (tenant_id, product_id, sort_order);
