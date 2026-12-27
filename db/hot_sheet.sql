-- name: GetInventorySnapshot :one
SELECT * FROM inventory_snapshot WHERE id = 1;

-- name: ListInventoryProductLines :many
SELECT DISTINCT product_line FROM sku_inventory ORDER BY product_line;

-- name: ListInventoryItems :many
SELECT * FROM sku_inventory WHERE product_line = ? ORDER BY sku;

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
