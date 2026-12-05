-- +goose Up
SET lock_timeout = '1s';
-- A public reply that cannot get a comment_reply slot within
-- public_reply_slot no longer holds the run or gets skipped: the run moves on
-- to its next step and the reply waits here for a slot (review item 2,
-- 6 Dec 2026). dispatched_at is set when its job is inserted.
CREATE TABLE public_reply_queue (
    run_id        bigint PRIMARY KEY REFERENCES runs (id) ON DELETE CASCADE,
    ig_account_id bigint NOT NULL REFERENCES ig_accounts (id) ON DELETE CASCADE,
    attempt       integer NOT NULL,
    queued_at     timestamptz NOT NULL,
    dispatched_at timestamptz
);
CREATE INDEX public_reply_queue_waiting_idx ON public_reply_queue (ig_account_id, queued_at) WHERE dispatched_at IS NULL;

-- +goose Down
DROP TABLE public_reply_queue;
