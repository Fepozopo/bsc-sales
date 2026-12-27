-- +goose Up
ALTER TABLE import_batches ADD COLUMN complete_through TEXT
    CHECK (complete_through IS NULL OR
           (status = 'committed' AND date(complete_through, '+0 days') IS complete_through
            AND complete_through > '0001-01-01'));

-- +goose Down
ALTER TABLE import_batches DROP COLUMN complete_through;
