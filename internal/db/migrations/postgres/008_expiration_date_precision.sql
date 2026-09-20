-- +goose Up

ALTER TABLE expirations ADD COLUMN date_precision TEXT NOT NULL DEFAULT 'day';

-- +goose Down

ALTER TABLE expirations DROP COLUMN date_precision;
