-- name: ListSalesSources :many
SELECT DISTINCT sales_source
FROM order_sales_sources
ORDER BY sales_source = '', sales_source;

-- name: ListInvoices :many
-- When filtering by SKU, only matching lines contribute to sales.
-- Sales sources are a JSON array; an empty parameter means all reportable sources.
-- Window totals cover every matching row, before the displayed page is selected.
WITH matching AS (
SELECT o.invoice_no, o.erp_invoice_type, o.invoice_date, o.customer_no, o.bill_to_name,
       s.salesperson_no, s.name AS salesperson_name, a.city, a.state, a.zip, a.country,
       CAST(CASE WHEN CAST(sqlc.arg(sku) AS TEXT) = '' THEN o.invoice_total
                 ELSE (SELECT SUM(l.extension_amount) FROM order_lines l
                        WHERE l.order_id = o.order_id AND l.item_code = sqlc.arg(sku) COLLATE NOCASE)
            END AS INTEGER) AS sales_amount
FROM orders o
JOIN salespeople s ON s.salesperson_no = o.salesperson_no
JOIN ship_to_addresses a ON a.address_id = o.ship_to_address_id
WHERE (CAST(sqlc.arg(search) AS TEXT) = '' OR o.customer_no = sqlc.arg(search)
       OR o.invoice_no = sqlc.arg(search)
       OR instr(lower(o.bill_to_name), lower(sqlc.arg(search))) > 0)
  AND (CAST(sqlc.arg(date_from) AS TEXT) = '' OR o.invoice_date >= sqlc.arg(date_from))
  AND (CAST(sqlc.arg(date_to) AS TEXT) = '' OR o.invoice_date <= sqlc.arg(date_to))
  AND (CAST(sqlc.arg(salesperson) AS TEXT) = ''
       OR instr(lower(o.salesperson_no), lower(sqlc.arg(salesperson))) > 0
       OR instr(lower(s.name), lower(sqlc.arg(salesperson))) > 0)
  AND (CAST(sqlc.arg(salesperson_no) AS TEXT) = '' OR o.salesperson_no = sqlc.arg(salesperson_no))
  AND (sqlc.arg(sku) = '' OR EXISTS (
       SELECT 1 FROM order_lines l WHERE l.order_id = o.order_id AND l.item_code = sqlc.arg(sku) COLLATE NOCASE
  ))
  AND EXISTS (
      SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = o.order_id
      AND (CAST(sqlc.arg(sales_sources) AS TEXT) = ''
           OR scope.sales_source IN (SELECT value FROM json_each(NULLIF(sqlc.arg(sales_sources), ''))))
   )
  AND (CAST(sqlc.arg(ship_to_ids) AS TEXT) = ''
       OR o.ship_to_address_id IN (SELECT value FROM json_each(NULLIF(sqlc.arg(ship_to_ids), ''))))
)
SELECT matching.*, COUNT(*) OVER () AS match_count,
       CAST(SUM(sales_amount) OVER () AS INTEGER) AS match_sales
FROM matching
ORDER BY invoice_date DESC, invoice_no DESC, erp_invoice_type
LIMIT sqlc.arg(page_size) OFFSET sqlc.arg(page_offset);

-- name: ListMapLocations :many
-- Return location totals instead of materializing an invoice list for the map.
-- Keep address IDs so ZIP drill-down can use the same geographic matches.
SELECT a.address_id, a.country, a.state, a.zip,
       COUNT(*) AS invoice_count, CAST(SUM(o.invoice_total) AS INTEGER) AS net_sales
FROM orders o
JOIN salespeople s ON s.salesperson_no = o.salesperson_no
JOIN ship_to_addresses a ON a.address_id = o.ship_to_address_id
WHERE (CAST(sqlc.arg(date_from) AS TEXT) = '' OR o.invoice_date >= sqlc.arg(date_from))
  AND (CAST(sqlc.arg(date_to) AS TEXT) = '' OR o.invoice_date <= sqlc.arg(date_to))
  AND (CAST(sqlc.arg(salesperson) AS TEXT) = ''
       OR instr(lower(o.salesperson_no), lower(sqlc.arg(salesperson))) > 0
       OR instr(lower(s.name), lower(sqlc.arg(salesperson))) > 0)
  AND EXISTS (
      SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = o.order_id
      AND (CAST(sqlc.arg(sales_sources) AS TEXT) = ''
           OR scope.sales_source IN (SELECT value FROM json_each(NULLIF(sqlc.arg(sales_sources), ''))))
  )
GROUP BY a.address_id;

-- name: GetSalesperson :one
-- A directory entry alone does not make a salesperson reportable.
SELECT s.salesperson_no, s.name
FROM salespeople s
WHERE s.salesperson_no = ?
  AND EXISTS (
      SELECT 1 FROM orders o
      WHERE o.salesperson_no = s.salesperson_no
        AND EXISTS (SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = o.order_id)
  );

-- name: FindInvoiceDocuments :many
-- Two rows are enough to detect an ambiguous number-only URL.
SELECT o.order_id, o.invoice_no, o.erp_invoice_type, o.invoice_date, o.customer_no, o.bill_to_name,
       s.salesperson_no, s.name AS salesperson_name, o.ship_to_name,
       a.address1, a.address2, a.address3, a.city, a.state, a.zip, a.country, o.invoice_total
FROM orders o
JOIN salespeople s ON s.salesperson_no = o.salesperson_no
JOIN ship_to_addresses a ON a.address_id = o.ship_to_address_id
WHERE o.invoice_no = sqlc.arg(invoice_no)
  AND (CAST(sqlc.arg(erp_invoice_type) AS TEXT) = '' OR o.erp_invoice_type = sqlc.arg(erp_invoice_type))
  AND EXISTS (
      SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = o.order_id
      AND (CAST(sqlc.arg(sales_sources) AS TEXT) = ''
           OR scope.sales_source IN (SELECT value FROM json_each(NULLIF(sqlc.arg(sales_sources), ''))))
  )
LIMIT 2;

-- name: ListInvoiceLines :many
SELECT item_code, item_code_desc, quantity_shipped, unit_price, extension_amount
FROM order_lines
WHERE order_id = ?
ORDER BY line_id;

-- name: GetCustomer :one
SELECT o.customer_no, o.bill_to_name
FROM orders o
WHERE o.customer_no = ?
  AND EXISTS (SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = o.order_id)
ORDER BY o.invoice_date DESC, o.invoice_no DESC
LIMIT 1;

-- name: ListInactiveCustomers :many
-- Rank purchases within the selected sales sources before applying the cutoff.
WITH purchases AS (
    SELECT customer_no, bill_to_name, invoice_no, erp_invoice_type, invoice_date,
           ROW_NUMBER() OVER (
               PARTITION BY customer_no ORDER BY invoice_date DESC, invoice_no DESC
           ) AS recency
    FROM orders o
    WHERE o.document_type = 'purchase'
      AND EXISTS (
          SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = o.order_id
          AND (CAST(sqlc.arg(sales_sources) AS TEXT) = ''
               OR scope.sales_source IN (SELECT value FROM json_each(NULLIF(sqlc.arg(sales_sources), ''))))
      )
)
SELECT customer_no, bill_to_name, invoice_no AS purchase_invoice_no, erp_invoice_type,
       invoice_date AS purchase_invoice_date, COUNT(*) OVER () AS match_count
FROM purchases
WHERE recency = 1 AND invoice_date <= CAST(sqlc.arg(cutoff) AS TEXT)
ORDER BY invoice_date, bill_to_name, customer_no
LIMIT sqlc.arg(page_size) OFFSET sqlc.arg(page_offset);

-- name: FindCustomerAddresses :many
-- Keep reportable addresses available as independent filters, even if a source
-- selection currently has no invoices at that address.
-- Display the latest name per address, while also matching older ship-to names.
WITH latest_at_address AS (
    SELECT o.ship_to_address_id, o.ship_to_name,
           MAX(INSTR(LOWER(o.ship_to_name), LOWER(sqlc.arg(address_search)))) OVER (
               PARTITION BY o.ship_to_address_id
           ) AS name_match,
           ROW_NUMBER() OVER (
               PARTITION BY o.ship_to_address_id
               ORDER BY o.invoice_date DESC, o.invoice_no DESC, o.order_id
           ) AS recency
    FROM orders o
    WHERE o.customer_no = sqlc.arg(customer_no)
      AND (CAST(sqlc.arg(address_id) AS INTEGER) = 0 OR o.ship_to_address_id = sqlc.arg(address_id))
      AND EXISTS (SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = o.order_id)
)
SELECT a.address_id, a.address1, a.address2, a.address3, a.city, a.state, a.zip, a.country,
       latest.ship_to_name
FROM latest_at_address latest
JOIN ship_to_addresses a ON a.address_id = latest.ship_to_address_id
WHERE latest.recency = 1
  AND (latest.name_match > 0
       OR INSTR(LOWER(a.address1 || ' ' || a.address2 || ' ' || a.address3), LOWER(sqlc.arg(address_search))) > 0
       OR INSTR(LOWER(a.city || ' ' || a.state || ' ' || a.zip || ' ' || a.country), LOWER(sqlc.arg(address_search))) > 0)
ORDER BY a.city, a.state, a.address1, a.address2, a.address3, a.zip, a.country, a.address_id
LIMIT sqlc.arg(result_limit);

-- name: GetCustomerHistorySummary :one
-- Count lines through the order index without loading item descriptions.
SELECT COUNT(*) AS invoice_count,
       CAST(COALESCE(SUM(o.invoice_total), 0) AS INTEGER) AS sales_total,
       CAST(COALESCE(MAX(o.invoice_date), '') AS TEXT) AS latest_invoice,
       CAST(COALESCE(SUM((SELECT COUNT(*) FROM order_lines l WHERE l.order_id = o.order_id)), 0) AS INTEGER) AS item_count
FROM orders o
WHERE o.customer_no = sqlc.arg(customer_no)
  AND (CAST(sqlc.arg(address_id) AS INTEGER) = 0 OR o.ship_to_address_id = sqlc.arg(address_id))
  AND (CAST(sqlc.arg(date_from) AS TEXT) = '' OR o.invoice_date >= sqlc.arg(date_from))
  AND (CAST(sqlc.arg(date_to) AS TEXT) = '' OR o.invoice_date <= sqlc.arg(date_to))
  AND EXISTS (
      SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = o.order_id
      AND (CAST(sqlc.arg(sales_sources) AS TEXT) = ''
           OR scope.sales_source IN (SELECT value FROM json_each(NULLIF(sqlc.arg(sales_sources), ''))))
  );

-- name: ListCustomerInvoices :many
SELECT o.invoice_no, o.erp_invoice_type, o.invoice_date, o.ship_to_name,
       a.address1, a.address2, a.address3, a.city, a.state, a.zip, a.country, o.invoice_total
FROM orders o
JOIN ship_to_addresses a ON a.address_id = o.ship_to_address_id
WHERE o.customer_no = sqlc.arg(customer_no)
  AND (CAST(sqlc.arg(address_id) AS INTEGER) = 0 OR o.ship_to_address_id = sqlc.arg(address_id))
  AND (CAST(sqlc.arg(date_from) AS TEXT) = '' OR o.invoice_date >= sqlc.arg(date_from))
  AND (CAST(sqlc.arg(date_to) AS TEXT) = '' OR o.invoice_date <= sqlc.arg(date_to))
  AND EXISTS (
      SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = o.order_id
      AND (CAST(sqlc.arg(sales_sources) AS TEXT) = ''
           OR scope.sales_source IN (SELECT value FROM json_each(NULLIF(sqlc.arg(sales_sources), ''))))
  )
ORDER BY o.invoice_date DESC, o.invoice_no DESC, o.erp_invoice_type, o.order_id
LIMIT sqlc.arg(page_size) OFFSET sqlc.arg(page_offset);

-- name: ListCustomerItems :many
SELECT o.invoice_no, o.erp_invoice_type, o.invoice_date, l.item_code, l.item_code_desc, l.quantity_shipped
FROM orders o
JOIN order_lines l ON l.order_id = o.order_id
WHERE o.customer_no = sqlc.arg(customer_no)
  AND (CAST(sqlc.arg(address_id) AS INTEGER) = 0 OR o.ship_to_address_id = sqlc.arg(address_id))
  AND (CAST(sqlc.arg(date_from) AS TEXT) = '' OR o.invoice_date >= sqlc.arg(date_from))
  AND (CAST(sqlc.arg(date_to) AS TEXT) = '' OR o.invoice_date <= sqlc.arg(date_to))
  AND EXISTS (
      SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = o.order_id
      AND (CAST(sqlc.arg(sales_sources) AS TEXT) = ''
           OR scope.sales_source IN (SELECT value FROM json_each(NULLIF(sqlc.arg(sales_sources), ''))))
  )
ORDER BY o.invoice_date DESC, o.invoice_no DESC, o.erp_invoice_type, o.order_id, l.line_id
LIMIT sqlc.arg(page_size) OFFSET sqlc.arg(page_offset);
