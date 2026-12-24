-- +goose Up
CREATE TABLE salespeople (
    salesperson_no TEXT PRIMARY KEY NOT NULL,
    name TEXT NOT NULL
) STRICT;

-- Keep the address separate from the name used when the invoice was issued.
CREATE TABLE ship_to_addresses (
    address_id INTEGER PRIMARY KEY,
    address1 TEXT NOT NULL,
    address2 TEXT NOT NULL,
    city TEXT NOT NULL,
    state TEXT NOT NULL,
    zip TEXT NOT NULL,
    country TEXT NOT NULL,
    UNIQUE (address1, address2, city, state, zip, country)
) STRICT;

CREATE TABLE orders (
    order_id INTEGER PRIMARY KEY,
    invoice_no TEXT NOT NULL UNIQUE,
    invoice_date TEXT NOT NULL,
    customer_no TEXT NOT NULL,
    bill_to_name TEXT NOT NULL,
    salesperson_no TEXT NOT NULL REFERENCES salespeople (salesperson_no),
    ship_to_address_id INTEGER NOT NULL REFERENCES ship_to_addresses (address_id),
    ship_to_name TEXT NOT NULL
) STRICT;

CREATE INDEX orders_customer_history ON orders (customer_no, invoice_date DESC, invoice_no DESC);

-- Demo scales are provisional: thousandths of a unit and USD cents.
CREATE TABLE order_lines (
    line_id INTEGER PRIMARY KEY,
    order_id INTEGER NOT NULL REFERENCES orders (order_id),
    item_code TEXT NOT NULL,
    item_code_desc TEXT NOT NULL,
    quantity_shipped INTEGER NOT NULL,
    unit_price INTEGER NOT NULL,
    extension_amount INTEGER NOT NULL
) STRICT;

CREATE INDEX order_lines_order ON order_lines (order_id);

-- +goose Down
DROP TABLE order_lines;
DROP TABLE orders;
DROP TABLE ship_to_addresses;
DROP TABLE salespeople;
