-- +goose Up
SET lock_timeout = '1s';
-- One row per throttle, account pause, retry or delivery check on a step
-- attempt: run_steps keeps one row per (step, attempt), so a second throttle
-- on the same attempt would overwrite the first one's code. Additive only.
CREATE TABLE run_events (
    id      bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    run_id  bigint NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
    step    text NOT NULL,
    attempt integer NOT NULL,
    kind    text NOT NULL CHECK (kind IN ('throttle', 'pause_account', 'retry', 'check')),
    code    integer NOT NULL DEFAULT 0,
    subcode integer NOT NULL DEFAULT 0,
    at      timestamptz NOT NULL
);
CREATE INDEX run_events_run_idx ON run_events (run_id);

-- When the message's route job (T2) ran: a replayed job finds it set and
-- changes nothing.
ALTER TABLE message_dedup ADD COLUMN routed_at timestamptz;
RESET lock_timeout;

-- +goose Down
ALTER TABLE message_dedup DROP COLUMN routed_at;
DROP TABLE run_events;
