-- +goose Up
SET lock_timeout = '1s';
-- The web migration (slice 2, Tasks 6, 7 and 12): admin sessions, the login
-- rate limit, Instagram Login state, Meta data-deletion requests and the
-- account's profile. Additive only; no default calls now().

-- A signed-in browser. id is the mc_session cookie (32 random bytes, hex);
-- csrf is the per-session token every write must carry.
CREATE TABLE sessions (
    id           text PRIMARY KEY,
    user_id      bigint NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    workspace_id bigint NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    csrf         text NOT NULL,
    created_at   timestamptz NOT NULL,
    last_seen_at timestamptz NOT NULL
);
CREATE INDEX sessions_user_idx ON sessions (user_id);

-- One row per failed sign-in, keyed 'email:<address>' and 'ip:<host>'; rows
-- older than the 15-minute window are deleted on the next attempt.
CREATE TABLE login_failures (
    key text NOT NULL,
    at  timestamptz NOT NULL
);
CREATE INDEX login_failures_key_at_idx ON login_failures (key, at);

-- Instagram Login state: one use, bound to the session that started it.
CREATE TABLE oauth_states (
    state      text PRIMARY KEY,
    session_id text NOT NULL REFERENCES sessions (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL
);

-- Meta data-deletion callbacks; code is the confirmation code Meta shows.
CREATE TABLE deletion_requests (
    code          text PRIMARY KEY,
    ig_account_id bigint REFERENCES ig_accounts (id) ON DELETE SET NULL,
    ig_user_id    text NOT NULL,
    status        text NOT NULL,
    created_at    timestamptz NOT NULL
);

ALTER TABLE ig_accounts
    ADD COLUMN username     text NOT NULL DEFAULT '',
    ADD COLUMN picture_url  text NOT NULL DEFAULT '',
    ADD COLUMN connected_at timestamptz;
RESET lock_timeout;

-- +goose Down
ALTER TABLE ig_accounts
    DROP COLUMN connected_at,
    DROP COLUMN picture_url,
    DROP COLUMN username;
DROP TABLE deletion_requests;
DROP TABLE oauth_states;
DROP TABLE login_failures;
DROP TABLE sessions;
