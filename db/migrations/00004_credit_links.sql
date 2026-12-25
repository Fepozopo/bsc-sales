-- +goose Up
-- Rebuild the invoice-number key while retaining existing order and line IDs.
CREATE TABLE revised_orders (
    order_id INTEGER PRIMARY KEY,
    invoice_no TEXT NOT NULL,
    invoice_date TEXT NOT NULL,
    customer_no TEXT NOT NULL,
    bill_to_name TEXT NOT NULL,
    salesperson_no TEXT NOT NULL REFERENCES salespeople (salesperson_no),
    ship_to_address_id INTEGER NOT NULL REFERENCES ship_to_addresses (address_id),
    ship_to_name TEXT NOT NULL,
    document_type TEXT CHECK (document_type IN ('purchase', 'credit')),
    division_no TEXT NOT NULL DEFAULT '',
    sales_source TEXT NOT NULL DEFAULT '',
    bill_to_address1 TEXT NOT NULL DEFAULT '',
    bill_to_address2 TEXT NOT NULL DEFAULT '',
    bill_to_address3 TEXT NOT NULL DEFAULT '',
    bill_to_city TEXT NOT NULL DEFAULT '',
    bill_to_state TEXT NOT NULL DEFAULT '',
    bill_to_zip TEXT NOT NULL DEFAULT '',
    bill_to_country TEXT NOT NULL DEFAULT '',
    invoice_total INTEGER NOT NULL DEFAULT 0,
    erp_invoice_type TEXT NOT NULL DEFAULT '',
    sales_order_no TEXT NOT NULL DEFAULT '',
    apply_to_invoice_no TEXT NOT NULL DEFAULT '',
    effective_sales_source TEXT NOT NULL DEFAULT '',
    UNIQUE (invoice_no, erp_invoice_type)
) STRICT;

CREATE TABLE revised_lines (
    line_id INTEGER PRIMARY KEY,
    order_id INTEGER NOT NULL REFERENCES revised_orders (order_id),
    item_code TEXT NOT NULL,
    item_code_desc TEXT NOT NULL,
    quantity_shipped INTEGER NOT NULL,
    unit_price INTEGER NOT NULL,
    extension_amount INTEGER NOT NULL
) STRICT;

INSERT INTO revised_orders (
    order_id, invoice_no, invoice_date, customer_no, bill_to_name, salesperson_no,
    ship_to_address_id, ship_to_name, document_type, division_no, sales_source,
    bill_to_address1, bill_to_address2, bill_to_address3, bill_to_city, bill_to_state,
    bill_to_zip, bill_to_country, invoice_total, effective_sales_source
)
SELECT order_id, invoice_no, invoice_date, customer_no, bill_to_name, salesperson_no,
       ship_to_address_id, ship_to_name, document_type, division_no, sales_source,
       bill_to_address1, bill_to_address2, bill_to_address3, bill_to_city, bill_to_state,
       bill_to_zip, bill_to_country, invoice_total, sales_source
FROM orders;

INSERT INTO revised_lines SELECT * FROM order_lines;
DROP TABLE order_lines;
DROP TABLE orders;
ALTER TABLE revised_orders RENAME TO orders;
ALTER TABLE revised_lines RENAME TO order_lines;

CREATE INDEX orders_customer_history ON orders (customer_no, invoice_date DESC, invoice_no DESC);
CREATE INDEX orders_by_date ON orders (invoice_date DESC, invoice_no DESC);
CREATE INDEX order_lines_order ON order_lines (order_id);
CREATE INDEX order_lines_item_order ON order_lines (item_code, order_id);

-- Only verified apply-to references are recorded as links.
CREATE TABLE order_credit_links (
    credit_order_id INTEGER PRIMARY KEY REFERENCES orders (order_id),
    invoice_order_id INTEGER NOT NULL REFERENCES orders (order_id),
    CHECK (credit_order_id <> invoice_order_id)
) STRICT;
CREATE INDEX order_credit_links_invoice ON order_credit_links (invoice_order_id);

-- A missing row means the document is held in review; '' is the Blank scope.
CREATE TABLE order_sales_sources (
    order_id INTEGER NOT NULL REFERENCES orders (order_id),
    sales_source TEXT NOT NULL,
    PRIMARY KEY (order_id, sales_source)
) STRICT, WITHOUT ROWID;
CREATE INDEX order_sales_sources_scope ON order_sales_sources (sales_source, order_id);

INSERT INTO order_sales_sources (order_id, sales_source)
SELECT order_id, sales_source FROM orders;
