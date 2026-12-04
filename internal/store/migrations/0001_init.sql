-- +goose Up
-- Schema from design section 7. No defaults call now(): every time is passed in
-- from clock.Clock. River's own tables are created by rivermigrate, not here.

CREATE TABLE users (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    google_sub    text UNIQUE,
    email         text NOT NULL UNIQUE,
    password_hash text
);

CREATE TABLE workspaces (
    id       bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    owner_id bigint NOT NULL REFERENCES users (id)
);

CREATE TABLE ig_accounts (
    id                 bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    workspace_id       bigint NOT NULL REFERENCES workspaces (id),
    ig_user_id         text NOT NULL UNIQUE,
    token_enc          bytea,
    token_expires_at   timestamptz,
    status             text NOT NULL DEFAULT 'active',
    last_subscribed_ok timestamptz
);

CREATE TABLE workflows (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    ig_account_id bigint NOT NULL REFERENCES ig_accounts (id),
    media_id     text NOT NULL,
    draft_steps  jsonb NOT NULL DEFAULT '[]',
    live_steps   jsonb NOT NULL DEFAULT '[]',
    keywords     text[] NOT NULL DEFAULT '{}',
    dm_keyword   text NOT NULL DEFAULT '',
    status       text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'paused', 'unpublished')),
    published_at timestamptz,
    UNIQUE (ig_account_id, media_id)
);

CREATE TABLE contacts (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    ig_account_id bigint NOT NULL REFERENCES ig_accounts (id),
    ig_user_id    text NOT NULL,
    username      text NOT NULL DEFAULT '',
    window_until  timestamptz,
    last_run_at   timestamptz,
    UNIQUE (ig_account_id, ig_user_id)
);

CREATE TABLE comments (
    comment_id    text PRIMARY KEY,
    ig_account_id bigint NOT NULL REFERENCES ig_accounts (id),
    media_id      text NOT NULL,
    contact_id    bigint REFERENCES contacts (id) ON DELETE SET NULL,
    text          text NOT NULL DEFAULT '',
    payload       jsonb,
    commented_at  timestamptz NOT NULL,
    received_at   timestamptz NOT NULL,
    outcome       text CHECK (outcome IN ('matched', 'repeat', 'repeat_moved', 'repeat_resent',
                                          'no_workflow', 'own', 'no_keyword'))
);

CREATE TABLE runs (
    id               bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    workflow_id      bigint NOT NULL REFERENCES workflows (id),
    comment_id       text REFERENCES comments (comment_id) ON DELETE SET NULL,
    steps            jsonb NOT NULL DEFAULT '[]',
    ig_account_id    bigint NOT NULL REFERENCES ig_accounts (id),
    contact_id       bigint NOT NULL REFERENCES contacts (id) ON DELETE CASCADE,
    origin           text NOT NULL CHECK (origin IN ('comment', 'dm')),
    state            text NOT NULL CHECK (state IN ('Queued', 'Held', 'Dispatched', 'Calling',
                                                    'Waiting', 'Done', 'Failed', 'Expired')),
    step             text NOT NULL CHECK (step IN ('public_reply', 'greeting', 'delivery_check',
                                                   'follow_check', 'follow_ask', 'link')),
    attempt          integer NOT NULL DEFAULT 1,
    greeting_resent  boolean NOT NULL DEFAULT false,
    limit_kind       text NOT NULL CHECK (limit_kind IN ('private_reply', 'send_api', 'comment_reply',
                                                         'profile_read', 'conv_read', 'all')),
    created_at       timestamptz NOT NULL,
    due_at           timestamptz NOT NULL,
    call_started_at  timestamptz,
    button_sent_at   timestamptz,
    expired_by       text NOT NULL DEFAULT '' CHECK (expired_by IN ('', 'deadline', 'unpublish')),
    UNIQUE (workflow_id, contact_id)
);

CREATE INDEX runs_queued_idx ON runs (ig_account_id, limit_kind, created_at) WHERE state = 'Queued';

CREATE TABLE run_steps (
    run_id             bigint NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
    step               text NOT NULL,
    attempt            integer NOT NULL,
    state              text NOT NULL CHECK (state IN ('sent', 'skipped', 'failed', 'uncertain')),
    meta_error_code    integer NOT NULL DEFAULT 0,
    meta_error_subcode integer NOT NULL DEFAULT 0,
    done_at            timestamptz NOT NULL,
    UNIQUE (run_id, step, attempt)
);

CREATE TABLE message_dedup (
    mid     text PRIMARY KEY,
    seen_at timestamptz NOT NULL
);

CREATE TABLE rate_buckets (
    ig_account_id      bigint NOT NULL REFERENCES ig_accounts (id),
    limit_kind         text NOT NULL,
    rate               double precision NOT NULL,
    ceiling            double precision NOT NULL,
    next_slot          timestamptz NOT NULL,
    paused_until       timestamptz,
    backoff_level      integer NOT NULL DEFAULT 0,
    busy_clean_hours   integer NOT NULL DEFAULT 0,
    PRIMARY KEY (ig_account_id, limit_kind)
);

CREATE TABLE dead_letters (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    payload     jsonb NOT NULL,
    error       text NOT NULL,
    received_at timestamptz NOT NULL
);

-- +goose Down
DROP TABLE dead_letters, rate_buckets, message_dedup, run_steps, runs, comments,
    contacts, workflows, ig_accounts, workspaces, users;
