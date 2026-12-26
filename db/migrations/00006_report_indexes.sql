-- +goose Up
-- Match the invoice explorer's case-insensitive SKU comparison.
CREATE INDEX order_lines_sku_sales ON order_lines (item_code COLLATE NOCASE, order_id, extension_amount);

-- Rank only purchase invoices in customer and date order.
CREATE INDEX orders_latest_purchase ON orders (customer_no, invoice_date DESC, invoice_no DESC)
WHERE document_type = 'purchase';

-- Limit ZIP drill-down candidates to orders at the selected addresses.
CREATE INDEX orders_ship_to_history ON orders (ship_to_address_id, invoice_date);

-- +goose Down
DROP INDEX orders_ship_to_history;
DROP INDEX orders_latest_purchase;
DROP INDEX order_lines_sku_sales;
