-- name: ListInvoices :many
-- Keep the full invoice's line count even when only one SKU contributes sales.
SELECT o.invoice_no, o.invoice_date, o.customer_no, o.bill_to_name,
       s.salesperson_no, s.name AS salesperson_name, a.city, a.state, a.zip, a.country,
       COUNT(l.line_id) AS line_count,
       CAST(COALESCE(SUM(CASE WHEN CAST(sqlc.arg(sku) AS TEXT) = '' OR l.item_code = sqlc.arg(sku)
                             THEN l.extension_amount ELSE 0 END), 0) AS INTEGER) AS sales_amount
FROM orders o
LEFT JOIN order_lines l ON l.order_id = o.order_id
JOIN salespeople s ON s.salesperson_no = o.salesperson_no
JOIN ship_to_addresses a ON a.address_id = o.ship_to_address_id
WHERE (CAST(sqlc.arg(search) AS TEXT) = '' OR o.customer_no = sqlc.arg(search)
       OR o.invoice_no = sqlc.arg(search)
       OR instr(lower(o.bill_to_name), lower(sqlc.arg(search))) > 0)
  AND (CAST(sqlc.arg(date_from) AS TEXT) = '' OR o.invoice_date >= sqlc.arg(date_from))
  AND (CAST(sqlc.arg(date_to) AS TEXT) = '' OR o.invoice_date <= sqlc.arg(date_to))
  AND (CAST(sqlc.arg(salesperson) AS TEXT) = '' OR o.salesperson_no = sqlc.arg(salesperson)
       OR instr(lower(s.name), lower(sqlc.arg(salesperson))) > 0)
  AND (CAST(sqlc.arg(salesperson_no) AS TEXT) = '' OR o.salesperson_no = sqlc.arg(salesperson_no))
GROUP BY o.order_id
HAVING sqlc.arg(sku) = '' OR COUNT(CASE WHEN l.item_code = sqlc.arg(sku) THEN 1 END) > 0
ORDER BY o.invoice_date DESC, o.invoice_no DESC;

-- name: GetSalesperson :one
SELECT salesperson_no, name
FROM salespeople
WHERE salesperson_no = ?;

-- name: GetInvoice :one
SELECT o.order_id, o.invoice_no, o.invoice_date, o.customer_no, o.bill_to_name,
       s.salesperson_no, s.name AS salesperson_name, o.ship_to_name,
       a.address1, a.address2, a.city, a.state, a.zip, a.country
FROM orders o
JOIN salespeople s ON s.salesperson_no = o.salesperson_no
JOIN ship_to_addresses a ON a.address_id = o.ship_to_address_id
WHERE o.invoice_no = ?;

-- name: ListInvoiceLines :many
SELECT item_code, item_code_desc, quantity_shipped, unit_price, extension_amount
FROM order_lines
WHERE order_id = ?
ORDER BY line_id;

-- name: GetCustomer :one
SELECT customer_no, bill_to_name
FROM orders
WHERE customer_no = ?
ORDER BY invoice_date DESC, invoice_no DESC
LIMIT 1;

-- name: ListInactiveCustomers :many
-- Rank purchases before applying the cutoff so only a later purchase resets inactivity.
WITH purchases AS (
    SELECT customer_no, bill_to_name, invoice_no, invoice_date,
           ROW_NUMBER() OVER (
               PARTITION BY customer_no ORDER BY invoice_date DESC, invoice_no DESC
           ) AS recency
    FROM orders
    WHERE document_type = 'purchase'
)
SELECT customer_no, bill_to_name, invoice_no AS purchase_invoice_no, invoice_date AS purchase_invoice_date
FROM purchases
WHERE recency = 1 AND invoice_date <= CAST(sqlc.arg(cutoff) AS TEXT)
ORDER BY invoice_date, bill_to_name, customer_no;

-- name: ListCustomerAddresses :many
-- Label each location with the name from the customer's most recent invoice there.
SELECT a.address_id, a.address1, a.address2, a.city, a.state, a.zip, a.country,
       o.ship_to_name
FROM ship_to_addresses a
JOIN orders o ON o.order_id = (
    SELECT history.order_id
    FROM orders history
    WHERE history.customer_no = ? AND history.ship_to_address_id = a.address_id
    ORDER BY history.invoice_date DESC, history.invoice_no DESC
    LIMIT 1
)
ORDER BY a.city, a.state, a.address1, a.address2, a.zip, a.country;

-- name: ListCustomerInvoices :many
SELECT o.invoice_no, o.invoice_date, o.ship_to_name,
       a.address1, a.address2, a.city, a.state, a.zip, a.country,
       CAST(COALESCE(SUM(l.extension_amount), 0) AS INTEGER) AS invoice_total
FROM orders o
JOIN ship_to_addresses a ON a.address_id = o.ship_to_address_id
LEFT JOIN order_lines l ON l.order_id = o.order_id
WHERE o.customer_no = sqlc.arg(customer_no)
  AND (CAST(sqlc.arg(address_id) AS INTEGER) = 0 OR o.ship_to_address_id = sqlc.arg(address_id))
  AND (CAST(sqlc.arg(date_from) AS TEXT) = '' OR o.invoice_date >= sqlc.arg(date_from))
  AND (CAST(sqlc.arg(date_to) AS TEXT) = '' OR o.invoice_date <= sqlc.arg(date_to))
GROUP BY o.order_id
ORDER BY o.invoice_date DESC, o.invoice_no DESC;

-- name: ListCustomerItems :many
SELECT o.invoice_no, o.invoice_date, l.item_code, l.item_code_desc, l.quantity_shipped
FROM orders o
JOIN order_lines l ON l.order_id = o.order_id
WHERE o.customer_no = sqlc.arg(customer_no)
  AND (CAST(sqlc.arg(address_id) AS INTEGER) = 0 OR o.ship_to_address_id = sqlc.arg(address_id))
  AND (CAST(sqlc.arg(date_from) AS TEXT) = '' OR o.invoice_date >= sqlc.arg(date_from))
  AND (CAST(sqlc.arg(date_to) AS TEXT) = '' OR o.invoice_date <= sqlc.arg(date_to))
ORDER BY o.invoice_date DESC, o.invoice_no DESC, l.line_id;
