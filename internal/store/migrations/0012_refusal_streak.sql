-- +goose Up
SET lock_timeout = '1s';
-- First DMs refused in a row with 100/2534001 (review item 3, 6 Dec 2026).
-- From the third, the private_reply bucket pauses 15 min, doubling to 60.
-- A sent first DM resets it.
ALTER TABLE rate_buckets ADD COLUMN refusal_streak integer NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE rate_buckets DROP COLUMN refusal_streak;
