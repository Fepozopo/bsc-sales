-- name: ListSalesSources :many
SELECT DISTINCT sales_source
FROM order_sales_sources
WHERE CAST(sqlc.arg(sales_sources) AS TEXT) = 'null'
   OR sales_source IN (SELECT value FROM json_each(NULLIF(sqlc.arg(sales_sources), '')))
ORDER BY sales_source = '', sales_source;

-- name: ListInvoices :many
-- When filtering by SKU, only matching lines contribute to sales.
-- The server supplies allowed source codes as a JSON array, or JSON null for all
-- reportable sources. The empty parameter grants nothing.
-- Read matching SKU lines once, then fetch display fields only for the selected page.
WITH sku_sales AS (
    SELECT l.order_id, SUM(l.extension_amount) AS sales_amount
    FROM order_lines l
    WHERE l.item_code = NULLIF(CAST(sqlc.arg(sku) AS TEXT), '') COLLATE NOCASE
    GROUP BY l.order_id
), searchable_orders AS (
    SELECT o.order_id, o.invoice_total, o.invoice_date, o.invoice_no, o.erp_invoice_type,
           o.salesperson_no, o.ship_to_address_id
    FROM orders o
    WHERE CAST(sqlc.arg(search) AS TEXT) = '' OR o.customer_no = sqlc.arg(search)
       OR o.invoice_no = sqlc.arg(search)
       OR instr(lower(o.bill_to_name), lower(sqlc.arg(search))) > 0
), candidates AS (
    SELECT o.order_id, o.invoice_total AS sales_amount
    FROM searchable_orders o
    WHERE CAST(sqlc.arg(sku) AS TEXT) = ''
      AND CAST(sqlc.arg(ship_to_ids) AS TEXT) = ''
    UNION ALL
    SELECT o.order_id, o.invoice_total
    FROM orders o
    WHERE CAST(sqlc.arg(sku) AS TEXT) = ''
      AND o.ship_to_address_id IN (SELECT value FROM json_each(NULLIF(sqlc.arg(ship_to_ids), '')))
    UNION ALL
    SELECT sku_sales.order_id, sku_sales.sales_amount FROM sku_sales
), page AS (
SELECT o.order_id, o.invoice_date, o.invoice_no, o.erp_invoice_type,
       CAST(c.sales_amount AS INTEGER) AS sales_amount,
       COUNT(*) OVER () AS match_count,
       CAST(SUM(c.sales_amount) OVER () AS INTEGER) AS match_sales
FROM candidates c
JOIN searchable_orders o ON o.order_id = c.order_id
WHERE (CAST(sqlc.arg(date_from) AS TEXT) = '' OR o.invoice_date >= sqlc.arg(date_from))
  AND (CAST(sqlc.arg(date_to) AS TEXT) = '' OR o.invoice_date <= sqlc.arg(date_to))
  AND (CAST(sqlc.arg(salesperson) AS TEXT) = ''
        OR instr(lower(o.salesperson_no), lower(sqlc.arg(salesperson))) > 0
        OR EXISTS (
            SELECT 1 FROM salespeople s WHERE s.salesperson_no = o.salesperson_no
              AND instr(lower(s.name), lower(sqlc.arg(salesperson))) > 0
        ))
  AND (CAST(sqlc.arg(salesperson_no) AS TEXT) = '' OR o.salesperson_no = sqlc.arg(salesperson_no))
  AND EXISTS (
      SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = o.order_id
      AND (CAST(sqlc.arg(sales_sources) AS TEXT) = 'null'
           OR scope.sales_source IN (SELECT value FROM json_each(NULLIF(sqlc.arg(sales_sources), ''))))
   )
   AND (CAST(sqlc.arg(ship_to_ids) AS TEXT) = ''
        OR o.ship_to_address_id IN (SELECT value FROM json_each(NULLIF(sqlc.arg(ship_to_ids), ''))))
ORDER BY o.invoice_date DESC, o.invoice_no DESC, o.erp_invoice_type
LIMIT sqlc.arg(page_size) OFFSET sqlc.arg(page_offset)
)
SELECT page.invoice_no, page.erp_invoice_type, page.invoice_date, o.customer_no, o.bill_to_name,
       s.salesperson_no, s.name AS salesperson_name, a.city, a.state, a.zip, a.country,
       page.sales_amount, page.match_count, page.match_sales
FROM page
JOIN orders o ON o.order_id = page.order_id
JOIN salespeople s ON s.salesperson_no = o.salesperson_no
JOIN ship_to_addresses a ON a.address_id = o.ship_to_address_id
ORDER BY page.invoice_date DESC, page.invoice_no DESC, page.erp_invoice_type;

-- name: ListMapLocations :many
-- Return one row per address for the national off-map count and map drill-down.
-- Only look up salesperson names when a salesperson filter is present.
SELECT a.address_id, a.country, a.state, a.zip,
       COUNT(*) AS invoice_count, CAST(SUM(o.invoice_total) AS INTEGER) AS net_sales
FROM orders o
JOIN ship_to_addresses a ON a.address_id = o.ship_to_address_id
WHERE (CAST(sqlc.arg(date_from) AS TEXT) = '' OR o.invoice_date >= sqlc.arg(date_from))
  AND (CAST(sqlc.arg(date_to) AS TEXT) = '' OR o.invoice_date <= sqlc.arg(date_to))
  AND (CAST(sqlc.arg(salesperson) AS TEXT) = ''
       OR instr(lower(o.salesperson_no), lower(sqlc.arg(salesperson))) > 0
        OR EXISTS (
            SELECT 1 FROM salespeople s WHERE s.salesperson_no = o.salesperson_no
              AND instr(lower(s.name), lower(sqlc.arg(salesperson))) > 0
        ))
  AND EXISTS (
      SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = o.order_id
      AND (CAST(sqlc.arg(sales_sources) AS TEXT) = 'null'
           OR scope.sales_source IN (SELECT value FROM json_each(NULLIF(sqlc.arg(sales_sources), ''))))
  )
GROUP BY a.address_id;

-- name: GetInvoiceCoverage :one
-- Backfills and failed attempts cannot move the confirmed cutoff backwards.
SELECT CAST(complete_through AS TEXT) AS complete_through
FROM import_batches
WHERE status = 'committed' AND complete_through IS NOT NULL
ORDER BY complete_through DESC
LIMIT 1;

-- name: ListSalesYears :many
-- Offer years with invoices within the account grant and confirmed coverage.
SELECT DISTINCT CAST(substr(o.invoice_date, 1, 4) AS INTEGER) AS invoice_year
FROM orders o
WHERE o.invoice_date <= CAST(sqlc.arg(through_date) AS TEXT)
AND EXISTS (
    SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = o.order_id
    AND (CAST(sqlc.arg(sales_sources) AS TEXT) = 'null'
         OR scope.sales_source IN (SELECT value FROM json_each(NULLIF(sqlc.arg(sales_sources), ''))))
)
ORDER BY invoice_year DESC;

-- name: ListMonthlySales :many
-- Keep the ranges separate so the date index can skip years between them.
SELECT CAST(substr(o.invoice_date, 1, 4) AS INTEGER) AS invoice_year,
       CAST(substr(o.invoice_date, 6, 2) AS INTEGER) AS invoice_month,
       CAST(SUM(o.invoice_total) AS INTEGER) AS net_sales
FROM orders o
WHERE ((o.invoice_date BETWEEN sqlc.arg(first_from) AND sqlc.arg(first_through))
    OR (o.invoice_date BETWEEN sqlc.arg(second_from) AND sqlc.arg(second_through)))
  AND EXISTS (
      SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = o.order_id
      AND (CAST(sqlc.arg(sales_sources) AS TEXT) = 'null'
           OR scope.sales_source IN (SELECT value FROM json_each(NULLIF(sqlc.arg(sales_sources), ''))))
  )
GROUP BY invoice_year, invoice_month;

-- name: GetSalesperson :one
-- A directory entry alone does not make a salesperson reportable.
SELECT s.salesperson_no, s.name
FROM salespeople s
WHERE s.salesperson_no = sqlc.arg(salesperson_no)
  AND EXISTS (
      SELECT 1 FROM orders o
      WHERE o.salesperson_no = s.salesperson_no
         AND EXISTS (
             SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = o.order_id
             AND (CAST(sqlc.arg(sales_sources) AS TEXT) = 'null'
                  OR scope.sales_source IN (SELECT value FROM json_each(NULLIF(sqlc.arg(sales_sources), ''))))
         )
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
      AND (CAST(sqlc.arg(sales_sources) AS TEXT) = 'null'
           OR scope.sales_source IN (SELECT value FROM json_each(NULLIF(sqlc.arg(sales_sources), ''))))
  )
LIMIT 2;

-- name: ListInvoiceLines :many
SELECT item_code, item_code_desc, quantity_shipped, unit_price, extension_amount
FROM order_lines l
WHERE l.order_id = sqlc.arg(order_id)
  AND EXISTS (
      SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = l.order_id
      AND (CAST(sqlc.arg(sales_sources) AS TEXT) = 'null'
           OR scope.sales_source IN (SELECT value FROM json_each(NULLIF(sqlc.arg(sales_sources), ''))))
  )
ORDER BY line_id;

-- name: GetCustomer :one
SELECT o.customer_no, o.bill_to_name
FROM orders o
WHERE o.customer_no = sqlc.arg(customer_no)
  AND EXISTS (
      SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = o.order_id
      AND (CAST(sqlc.arg(sales_sources) AS TEXT) = 'null'
           OR scope.sales_source IN (SELECT value FROM json_each(NULLIF(sqlc.arg(sales_sources), ''))))
  )
ORDER BY o.invoice_date DESC, o.invoice_no DESC
LIMIT 1;

-- name: ListInactiveCustomers :many
-- Rank purchases within the selected sales sources before applying the cutoff.
-- Keep the ranking on the purchase index and look up names only for matches.
WITH purchases AS (
    SELECT order_id, customer_no, invoice_no, invoice_date,
           ROW_NUMBER() OVER (
               PARTITION BY customer_no ORDER BY invoice_date DESC, invoice_no DESC
           ) AS recency
    FROM orders o
    WHERE o.document_type = 'purchase'
      AND EXISTS (
          SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = o.order_id
           AND (CAST(sqlc.arg(sales_sources) AS TEXT) = 'null'
               OR scope.sales_source IN (SELECT value FROM json_each(NULLIF(sqlc.arg(sales_sources), ''))))
      )
)
SELECT p.customer_no, o.bill_to_name, p.invoice_no AS purchase_invoice_no, o.erp_invoice_type,
       p.invoice_date AS purchase_invoice_date, COUNT(*) OVER () AS match_count
FROM purchases p JOIN orders o ON o.order_id = p.order_id
WHERE p.recency = 1 AND p.invoice_date <= CAST(sqlc.arg(cutoff) AS TEXT)
ORDER BY p.invoice_date, o.bill_to_name, p.customer_no
LIMIT sqlc.arg(page_size) OFFSET sqlc.arg(page_offset);

-- name: GetCustomerAddress :one
-- Resolve the exact address for existing customer history links.
SELECT a.address_id, a.address1, a.address2, a.address3, a.city, a.state, a.zip, a.country,
       o.ship_to_name
FROM orders o JOIN ship_to_addresses a ON a.address_id = o.ship_to_address_id
WHERE o.customer_no = sqlc.arg(customer_no) AND o.ship_to_address_id = sqlc.arg(address_id)
  AND EXISTS (
      SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = o.order_id
      AND (CAST(sqlc.arg(sales_sources) AS TEXT) = 'null'
           OR scope.sales_source IN (SELECT value FROM json_each(NULLIF(sqlc.arg(sales_sources), ''))))
  )
ORDER BY o.invoice_date DESC, o.invoice_no DESC, o.order_id
LIMIT 1;

-- name: SearchCustomerAddressIDs :many
-- Match historical names and full addresses once, so a renamed location keeps its full history.
SELECT DISTINCT o.ship_to_address_id
FROM orders o JOIN ship_to_addresses a ON a.address_id = o.ship_to_address_id
WHERE o.customer_no = sqlc.arg(customer_no)
  AND (INSTR(LOWER(o.ship_to_name), LOWER(sqlc.arg(address_search))) > 0
       OR INSTR(LOWER(a.address1 || ' ' || a.address2 || ' ' || a.address3), LOWER(sqlc.arg(address_search))) > 0
       OR INSTR(LOWER(a.city || ' ' || a.state || ' ' || a.zip || ' ' || a.country), LOWER(sqlc.arg(address_search))) > 0)
  AND EXISTS (
      SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = o.order_id
      AND (CAST(sqlc.arg(sales_sources) AS TEXT) = 'null'
           OR scope.sales_source IN (SELECT value FROM json_each(NULLIF(sqlc.arg(sales_sources), ''))))
  );

-- name: GetCustomerHistorySummary :one
-- Use the full total unless a SKU is selected. A NULL line sum means no match;
-- zero-dollar matching lines still count.
WITH history AS (
    SELECT o.order_id, o.invoice_date,
           CASE WHEN CAST(sqlc.arg(sku) AS TEXT) = '' THEN o.invoice_total
                ELSE (SELECT SUM(l.extension_amount) FROM order_lines l
                      WHERE l.order_id = o.order_id AND l.item_code = sqlc.arg(sku) COLLATE NOCASE)
           END AS sales_amount
    FROM orders o
    WHERE o.customer_no = sqlc.arg(customer_no)
      AND (CAST(sqlc.arg(address_ids) AS TEXT) = ''
           OR o.ship_to_address_id IN (SELECT value FROM json_each(NULLIF(sqlc.arg(address_ids), ''))))
      AND (CAST(sqlc.arg(date_from) AS TEXT) = '' OR o.invoice_date >= sqlc.arg(date_from))
      AND (CAST(sqlc.arg(date_to) AS TEXT) = '' OR o.invoice_date <= sqlc.arg(date_to))
      AND EXISTS (
          SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = o.order_id
          AND (CAST(sqlc.arg(sales_sources) AS TEXT) = 'null'
               OR scope.sales_source IN (SELECT value FROM json_each(NULLIF(sqlc.arg(sales_sources), ''))))
      )
)
SELECT COUNT(*) AS invoice_count,
       CAST(COALESCE(SUM(h.sales_amount), 0) AS INTEGER) AS sales_total,
       CAST(COALESCE(MAX(h.invoice_date), '') AS TEXT) AS latest_invoice,
       CAST(COALESCE(SUM((
           SELECT COUNT(*) FROM order_lines l WHERE l.order_id = h.order_id
             AND (CAST(sqlc.arg(sku) AS TEXT) = '' OR l.item_code = sqlc.arg(sku) COLLATE NOCASE)
       )), 0) AS INTEGER) AS item_count
FROM history h
WHERE h.sales_amount IS NOT NULL;

-- name: ListCustomerInvoices :many
-- Keep the invoice row once and use only matching line extensions when filtered.
WITH history AS (
    SELECT o.order_id, o.invoice_no, o.erp_invoice_type, o.invoice_date, o.ship_to_name, o.ship_to_address_id,
           CASE WHEN CAST(sqlc.arg(sku) AS TEXT) = '' THEN o.invoice_total
                ELSE (SELECT SUM(l.extension_amount) FROM order_lines l
                      WHERE l.order_id = o.order_id AND l.item_code = sqlc.arg(sku) COLLATE NOCASE)
           END AS sales_amount
    FROM orders o
    WHERE o.customer_no = sqlc.arg(customer_no)
      AND (CAST(sqlc.arg(address_ids) AS TEXT) = ''
           OR o.ship_to_address_id IN (SELECT value FROM json_each(NULLIF(sqlc.arg(address_ids), ''))))
      AND (CAST(sqlc.arg(date_from) AS TEXT) = '' OR o.invoice_date >= sqlc.arg(date_from))
      AND (CAST(sqlc.arg(date_to) AS TEXT) = '' OR o.invoice_date <= sqlc.arg(date_to))
      AND EXISTS (
          SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = o.order_id
          AND (CAST(sqlc.arg(sales_sources) AS TEXT) = 'null'
               OR scope.sales_source IN (SELECT value FROM json_each(NULLIF(sqlc.arg(sales_sources), ''))))
      )
)
SELECT h.invoice_no, h.erp_invoice_type, h.invoice_date, h.ship_to_name,
       a.address1, a.address2, a.address3, a.city, a.state, a.zip, a.country,
       CAST(h.sales_amount AS INTEGER) AS sales_amount
FROM history h
JOIN ship_to_addresses a ON a.address_id = h.ship_to_address_id
WHERE h.sales_amount IS NOT NULL
ORDER BY h.invoice_date DESC, h.invoice_no DESC, h.erp_invoice_type, h.order_id
LIMIT sqlc.arg(page_size) OFFSET sqlc.arg(page_offset);

-- name: ListCustomerItems :many
SELECT o.invoice_no, o.erp_invoice_type, o.invoice_date, l.item_code, l.item_code_desc, l.quantity_shipped
FROM orders o
JOIN order_lines l ON l.order_id = o.order_id
WHERE o.customer_no = sqlc.arg(customer_no)
   AND (CAST(sqlc.arg(sku) AS TEXT) = '' OR l.item_code = sqlc.arg(sku) COLLATE NOCASE)
  AND (CAST(sqlc.arg(address_ids) AS TEXT) = ''
       OR o.ship_to_address_id IN (SELECT value FROM json_each(NULLIF(sqlc.arg(address_ids), ''))))
  AND (CAST(sqlc.arg(date_from) AS TEXT) = '' OR o.invoice_date >= sqlc.arg(date_from))
  AND (CAST(sqlc.arg(date_to) AS TEXT) = '' OR o.invoice_date <= sqlc.arg(date_to))
  AND EXISTS (
      SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = o.order_id
      AND (CAST(sqlc.arg(sales_sources) AS TEXT) = 'null'
           OR scope.sales_source IN (SELECT value FROM json_each(NULLIF(sqlc.arg(sales_sources), ''))))
  )
 ORDER BY o.invoice_date DESC, o.invoice_no DESC, o.erp_invoice_type, o.order_id, l.line_id
 LIMIT sqlc.arg(page_size) OFFSET sqlc.arg(page_offset);

-- name: GetVisibleInvoiceItem :one
-- Prefer the latest available description from a document the account can see.
SELECT l.item_code, l.item_code_desc
FROM order_lines l JOIN orders o ON o.order_id = l.order_id
WHERE l.item_code = sqlc.arg(sku) COLLATE NOCASE
  AND EXISTS (
      SELECT 1 FROM order_sales_sources scope WHERE scope.order_id = o.order_id
      AND (CAST(sqlc.arg(sales_sources) AS TEXT) = 'null'
           OR scope.sales_source IN (SELECT value FROM json_each(NULLIF(sqlc.arg(sales_sources), ''))))
  )
ORDER BY l.item_code_desc = '', o.invoice_date DESC, o.order_id DESC, l.line_id
LIMIT 1;
