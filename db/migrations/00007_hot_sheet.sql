-- +goose Up
CREATE TABLE inventory_snapshot (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    report_date TEXT NOT NULL,
    imported_at TEXT NOT NULL,
    filename TEXT NOT NULL,
    item_count INTEGER NOT NULL CHECK (item_count > 0),
    product_line_count INTEGER NOT NULL CHECK (product_line_count > 0)
) STRICT;

-- Quantities are thousandths of a unit; sales dollars are USD cents.
CREATE TABLE sku_inventory (
    sku TEXT COLLATE NOCASE PRIMARY KEY NOT NULL,
    product_line TEXT NOT NULL,
    class_description TEXT NOT NULL,
    status TEXT NOT NULL,
    description TEXT NOT NULL,
    occasion TEXT NOT NULL,
    upc TEXT NOT NULL,
    foil TEXT NOT NULL,
    card_size TEXT NOT NULL,
    royalty_code TEXT NOT NULL,
    inactive INTEGER NOT NULL CHECK (inactive IN (0, 1)),
    on_hand INTEGER NOT NULL,
    on_po INTEGER NOT NULL,
    on_sales_order INTEGER NOT NULL,
    on_backorder INTEGER NOT NULL,
    sold_ytd INTEGER NOT NULL,
    issued_ytd INTEGER NOT NULL,
    sales_ytd INTEGER NOT NULL,
    sold_py INTEGER NOT NULL,
    issued_py INTEGER NOT NULL,
    sales_py INTEGER NOT NULL
) STRICT;
CREATE INDEX sku_inventory_product_line ON sku_inventory (product_line, sku);

-- +goose Down
DROP TABLE sku_inventory;
DROP TABLE inventory_snapshot;
