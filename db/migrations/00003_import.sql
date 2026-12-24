-- +goose Up
-- Rebuild the address key to include all three source address lines. Copy the
-- dependent tables before removing the old ones so foreign keys stay valid.
CREATE TABLE import_addresses (
    address_id INTEGER PRIMARY KEY,
    address1 TEXT NOT NULL,
    address2 TEXT NOT NULL,
    address3 TEXT NOT NULL DEFAULT '',
    city TEXT NOT NULL,
    state TEXT NOT NULL,
    zip TEXT NOT NULL,
    country TEXT NOT NULL,
    UNIQUE (address1, address2, address3, city, state, zip, country)
) STRICT;

CREATE TABLE import_orders (
    order_id INTEGER PRIMARY KEY,
    invoice_no TEXT NOT NULL UNIQUE,
    invoice_date TEXT NOT NULL,
    customer_no TEXT NOT NULL,
    bill_to_name TEXT NOT NULL,
    salesperson_no TEXT NOT NULL REFERENCES salespeople (salesperson_no),
    ship_to_address_id INTEGER NOT NULL REFERENCES import_addresses (address_id),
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
    invoice_total INTEGER NOT NULL DEFAULT 0
) STRICT;

CREATE TABLE import_lines (
    line_id INTEGER PRIMARY KEY,
    order_id INTEGER NOT NULL REFERENCES import_orders (order_id),
    item_code TEXT NOT NULL,
    item_code_desc TEXT NOT NULL,
    quantity_shipped INTEGER NOT NULL,
    unit_price INTEGER NOT NULL,
    extension_amount INTEGER NOT NULL
) STRICT;

INSERT INTO import_addresses (address_id, address1, address2, city, state, zip, country)
SELECT address_id, address1, address2, city, state, zip, country FROM ship_to_addresses;

-- Existing unit prices used cents; the historical exports need millionths of a dollar.
INSERT INTO import_orders (
    order_id, invoice_no, invoice_date, customer_no, bill_to_name, salesperson_no,
    ship_to_address_id, ship_to_name, document_type, invoice_total
)
SELECT o.order_id, o.invoice_no, o.invoice_date, o.customer_no, o.bill_to_name, o.salesperson_no,
       o.ship_to_address_id, o.ship_to_name, o.document_type,
       COALESCE((SELECT SUM(l.extension_amount) FROM order_lines l WHERE l.order_id = o.order_id), 0)
FROM orders o;

INSERT INTO import_lines (line_id, order_id, item_code, item_code_desc, quantity_shipped, unit_price, extension_amount)
SELECT line_id, order_id, item_code, item_code_desc, quantity_shipped, unit_price * 10000, extension_amount
FROM order_lines;

DROP TABLE order_lines;
DROP TABLE orders;
DROP TABLE ship_to_addresses;
ALTER TABLE import_addresses RENAME TO ship_to_addresses;
ALTER TABLE import_orders RENAME TO orders;
ALTER TABLE import_lines RENAME TO order_lines;

CREATE INDEX orders_customer_history ON orders (customer_no, invoice_date DESC, invoice_no DESC);
CREATE INDEX orders_by_date ON orders (invoice_date DESC, invoice_no DESC);
CREATE INDEX order_lines_order ON order_lines (order_id);
CREATE INDEX order_lines_item_order ON order_lines (item_code, order_id);

CREATE TABLE import_batches (
    batch_id INTEGER PRIMARY KEY,
    operator TEXT NOT NULL,
    started_at TEXT NOT NULL,
    completed_at TEXT NOT NULL,
    sources TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('committed', 'conflict', 'failed')),
    new_invoices INTEGER NOT NULL,
    unchanged_invoices INTEGER NOT NULL,
    conflicting_invoices INTEGER NOT NULL
) STRICT;
