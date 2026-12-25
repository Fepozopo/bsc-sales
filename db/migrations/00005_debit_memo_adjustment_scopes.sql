-- +goose Up
-- Enable reporting for debit memos and adjustments already imported under
-- their original scopes. The stored purchase classification stays unchanged.
INSERT INTO order_sales_sources (order_id, sales_source)
SELECT order_id, effective_sales_source
FROM orders
WHERE erp_invoice_type IN ('DM', 'AD')
ON CONFLICT (order_id, sales_source) DO NOTHING;
