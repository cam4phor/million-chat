-- +goose Up
SET lock_timeout = '1s';
-- Indexes for the retention job (design §4.2): the foreign-key checks that
-- fire when a comment or contact is deleted (runs.comment_id SET NULL,
-- runs.contact_id and comments.contact_id CASCADE) and the age scans of each
-- rule. Additive only. Plain CREATE INDEX is fine here because the tables are
-- empty or small at the first release. A later index on a big table must use
-- a migration with the goose NO TRANSACTION annotation and CREATE INDEX
-- CONCURRENTLY, so no lock is held longer than 1 s (§9.8).
CREATE INDEX runs_comment_idx ON runs (comment_id);
CREATE INDEX runs_contact_idx ON runs (contact_id);
CREATE INDEX runs_ended_created_idx ON runs (created_at) WHERE state IN ('Done', 'Failed', 'Expired');
-- The expression is the contact rule's idle time (retention.go).
CREATE INDEX contacts_idle_idx ON contacts ((COALESCE(GREATEST(last_run_at, window_until), '-infinity'::timestamptz)));
CREATE INDEX comments_contact_idx ON comments (contact_id);
CREATE INDEX comments_received_idx ON comments (received_at);
CREATE INDEX message_dedup_seen_idx ON message_dedup (seen_at);
CREATE INDEX dead_letters_received_idx ON dead_letters (received_at);
CREATE INDEX run_events_at_idx ON run_events (at);
CREATE INDEX sessions_last_seen_idx ON sessions (last_seen_at);
CREATE INDEX login_failures_at_idx ON login_failures (at);
CREATE INDEX oauth_states_created_idx ON oauth_states (created_at);
RESET lock_timeout;

-- +goose Down
SET lock_timeout = '1s';
DROP INDEX login_failures_at_idx, contacts_idle_idx, oauth_states_created_idx, sessions_last_seen_idx, run_events_at_idx, dead_letters_received_idx,
    message_dedup_seen_idx, comments_received_idx, comments_contact_idx, runs_ended_created_idx,
    runs_contact_idx, runs_comment_idx;
RESET lock_timeout;
