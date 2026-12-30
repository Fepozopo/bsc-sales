-- name: GetInventorySnapshot :one
SELECT * FROM inventory_snapshot WHERE id = 1;

-- name: GetHotSheetInvoiceRevision :one
-- Backfills can change Hot Sheets without advancing the confirmed coverage date.
SELECT CAST(COALESCE((
    SELECT CAST(batch_id AS TEXT) || ':' || completed_at
    FROM import_batches WHERE status = 'committed'
    ORDER BY batch_id DESC LIMIT 1
), '') AS TEXT) AS invoice_revision;

-- name: ListInventoryProductLines :many
SELECT DISTINCT product_line FROM sku_inventory ORDER BY product_line;

-- name: ListInventoryItems :many
SELECT * FROM sku_inventory WHERE product_line = ? ORDER BY sku;

-- name: GetItemInventory :one
-- Read item attributes and dated stock quantities from the same published snapshot.
SELECT i.sku, i.product_line, i.description, i.class_description, i.upc, i.card_size,
       i.occasion, i.foil, i.royalty_code, i.status, i.inactive,
       i.on_hand, i.on_po, i.on_sales_order, i.on_backorder, s.report_date
FROM sku_inventory i
CROSS JOIN inventory_snapshot s
WHERE i.sku = sqlc.arg(sku) AND s.id = 1;

-- name: SearchInventoryItems :many
-- Scope matches and their count to the product lines allowed by the account.
-- Treat the search as literal text and show exact SKU or UPC matches first.
WITH matches AS (
    SELECT i.sku, i.description, i.upc,
           CASE WHEN i.sku = NULLIF(CAST(sqlc.arg(search) AS TEXT), '')
                     OR i.upc = NULLIF(sqlc.arg(search), '') THEN 0 ELSE 1 END AS match_rank
    FROM sku_inventory i
    CROSS JOIN inventory_snapshot s
    WHERE s.id = 1
      AND i.product_line IN (SELECT value FROM json_each(CAST(sqlc.arg(product_lines) AS TEXT)))
      AND (CAST(sqlc.arg(search) AS TEXT) = ''
           OR instr(lower(i.sku), lower(sqlc.arg(search))) > 0
           OR instr(lower(i.description), lower(sqlc.arg(search))) > 0
           OR instr(i.upc, sqlc.arg(search)) > 0)
)
SELECT sku, description, upc, COUNT(*) OVER () AS match_count
FROM matches
ORDER BY match_rank, sku
LIMIT sqlc.arg(page_size) OFFSET sqlc.arg(page_offset);

-- name: ListMonthlyInventoryDemand :many
-- Warehouse demand spans all sales sources. QuantityShipped already includes
-- kit components. Sage reports returned quantities separately from sold units,
-- so credit memos and other non-shipment documents do not reduce demand.
-- CROSS JOIN keeps SQLite from pairing each inventory SKU with all shipment
-- orders before looking up matching lines when planner statistics are present.
SELECT i.sku, CAST(substr(o.invoice_date, 1, 7) AS TEXT) AS invoice_month,
       CAST(sum(l.quantity_shipped) AS INTEGER) AS shipped
FROM sku_inventory i
CROSS JOIN order_lines l ON l.item_code COLLATE NOCASE = i.sku
CROSS JOIN orders o ON o.order_id = l.order_id
WHERE i.product_line = sqlc.arg(product_line)
  AND o.erp_invoice_type = 'IN'
  AND o.invoice_date >= sqlc.arg(date_from) AND o.invoice_date < sqlc.arg(date_before)
GROUP BY i.sku, substr(o.invoice_date, 1, 7);
