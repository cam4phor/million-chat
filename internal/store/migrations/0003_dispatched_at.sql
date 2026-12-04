-- +goose Up
SET lock_timeout = '1s';
-- When the dispatcher marked the run Dispatched (ruling R32): the sweeper's
-- "Dispatched for more than 2 minutes" clock (design §8.5). Additive only.
ALTER TABLE runs ADD COLUMN dispatched_at timestamptz;
RESET lock_timeout;

-- +goose Down
ALTER TABLE runs DROP COLUMN dispatched_at;
