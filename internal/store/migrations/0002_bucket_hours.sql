-- +goose Up
-- Hour bookkeeping for the dispatcher (design §8.6 Greeting ramp, ruling R28):
-- what the bucket did in the current hour, and how long a throttle holds the
-- greeting rate.
ALTER TABLE rate_buckets
    ADD COLUMN hour_started_at   timestamptz,
    ADD COLUMN hour_released     integer NOT NULL DEFAULT 0,
    ADD COLUMN hour_backlog_left boolean NOT NULL DEFAULT false,
    ADD COLUMN hour_throttled    boolean NOT NULL DEFAULT false,
    ADD COLUMN ramp_hold_until   timestamptz;

-- +goose Down
ALTER TABLE rate_buckets
    DROP COLUMN hour_started_at,
    DROP COLUMN hour_released,
    DROP COLUMN hour_backlog_left,
    DROP COLUMN hour_throttled,
    DROP COLUMN ramp_hold_until;
