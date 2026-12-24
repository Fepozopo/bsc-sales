INSERT INTO salespeople (salesperson_no, name) VALUES
    ('007', 'Alex Rivera'),
    ('012', 'Morgan Chen'),
    ('024', 'Samir Patel');

INSERT INTO ship_to_addresses (address_id, address1, address2, city, state, zip, country) VALUES
    (1, '100 Sample Avenue', 'Suite 100', 'Portland', 'OR', '97201', 'US'),
    (2, '100 Sample Avenue', 'Suite 200', 'Portland', 'OR', '97201-1200', 'US'),
    (3, '20 Example Lane', '', 'Boise', 'ID', '83702', 'US'),
    (4, '5 Demo Way', '', 'Burlington', 'VT', '05401', 'US'),
    (5, '11 Sample Court', '', 'Eugene', 'OR', '97401', 'US'),
    (6, '30 Example Way', '', 'Portland', 'OR', '97201', '');

INSERT INTO orders (order_id, invoice_no, invoice_date, customer_no, bill_to_name, salesperson_no,
                    ship_to_address_id, ship_to_name, document_type) VALUES
    (1, '000101', '2026-05-04', '00042', 'Juniper Paper Co.', '007', 1, 'Juniper Receiving', 'purchase'),
    (2, '000102', '2026-05-09', '00042', 'Juniper Paper Co.', '007', 1, 'Juniper Studio', 'purchase'),
    (3, '000103', '2026-05-14', '00042', 'Juniper Paper Co.', '012', 2, 'Juniper Receiving', 'purchase'),
    (4, '000104', '2026-05-18', '00057', 'Larkspur Books', '012', 3, 'Larkspur Stockroom', 'purchase'),
    (5, '000105', '2026-05-22', '00057', 'Larkspur Books', '012', 3, 'Larkspur Stockroom', 'credit'),
    (6, '000106', '2024-10-18', '00063', 'Blue Finch Supply', '024', 4, 'Blue Finch Receiving', 'purchase'),
    (7, '000107', '2026-06-01', '00071', 'Foxglove Gifts', '024', 5, 'Foxglove Stockroom', 'purchase'),
    (8, '000108', '2026-06-02', '00071', 'Foxglove Gifts', '024', 6, 'Foxglove Outlet', 'purchase');

-- Quantity uses thousandths, prices use USD millionths, and extensions use cents.
-- The first line's discount means its $30 extension differs from quantity × price.
INSERT INTO order_lines (order_id, item_code, item_code_desc, quantity_shipped, unit_price, extension_amount) VALUES
    (1, 'PAD-01', 'Pocket notepad', 2000, 20000000, 3000),
    (1, 'BOX-02', 'Counter display box', 1000, 70000000, 7000),
    (2, 'INK-03', 'Indigo ink refill', 1500, 12000000, 1800),
    (3, 'PAD-01', 'Pocket notepad', 3000, 20000000, 6000),
    (3, 'TAG-04', 'Kraft gift tag', 10000, 1500000, 1500),
    (4, 'PAD-01', 'Pocket notepad', 4000, 20000000, 8000),
    (5, 'PAD-01', 'Pocket notepad', -1000, 20000000, -2000),
    (6, 'RUL-05', 'Desk ruler', 5000, 9000000, 4500),
    (7, 'CARD-06', 'Blank greeting card', 5000, 5000000, 2500),
    (8, 'CARD-06', 'Blank greeting card', 3000, 4000000, 1200);

UPDATE orders SET invoice_total = (
    SELECT SUM(extension_amount) FROM order_lines WHERE order_lines.order_id = orders.order_id
);
