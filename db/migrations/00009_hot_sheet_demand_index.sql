-- +goose Up
-- Cover the Hot Sheet's case-insensitive SKU lookup and shipped-unit sum
-- so SQLite can read matching quantities without fetching the invoice lines.
CREATE INDEX order_lines_sku_demand ON order_lines (item_code COLLATE NOCASE, order_id, quantity_shipped);

-- +goose Down
DROP INDEX order_lines_sku_demand;
