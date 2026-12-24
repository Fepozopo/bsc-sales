-- +goose Up
-- Leave existing documents unclassified until their source type is known.
ALTER TABLE orders ADD COLUMN document_type TEXT CHECK (document_type IN ('purchase', 'credit'));

-- +goose Down
ALTER TABLE orders DROP COLUMN document_type;
