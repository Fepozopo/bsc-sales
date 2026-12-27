-- name: GetInventorySnapshot :one
SELECT * FROM inventory_snapshot WHERE id = 1;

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

-- name: ListMonthlyInventoryDemand :many
-- Warehouse demand spans all sales sources. QuantityShipped already includes
-- kit components. Sage reports returned quantities separately from sold units,
-- so credit memos and other non-shipment documents do not reduce demand.
SELECT i.sku, CAST(substr(o.invoice_date, 1, 7) AS TEXT) AS invoice_month,
       CAST(sum(l.quantity_shipped) AS INTEGER) AS shipped
FROM sku_inventory i
JOIN order_lines l ON l.item_code COLLATE NOCASE = i.sku
JOIN orders o ON o.order_id = l.order_id
WHERE i.product_line = sqlc.arg(product_line)
  AND o.erp_invoice_type = 'IN'
  AND o.invoice_date >= sqlc.arg(date_from) AND o.invoice_date < sqlc.arg(date_before)
GROUP BY i.sku, substr(o.invoice_date, 1, 7);
