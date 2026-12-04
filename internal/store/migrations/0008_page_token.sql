-- +goose Up
SET lock_timeout = '1s';
-- An account can send DMs with the token of the Facebook Page linked to its
-- Instagram account; Meta meters those sends per Page. The Page token is
-- sealed like token_enc and never expires on its own. Additive only.
ALTER TABLE ig_accounts
    ADD COLUMN page_id        text,
    ADD COLUMN page_name      text,
    ADD COLUMN page_token_enc bytea;
-- A Facebook Login state names the account the Page is for; an Instagram
-- Login state leaves it NULL. Each callback accepts only its own kind.
ALTER TABLE oauth_states
    ADD COLUMN ig_account_id bigint REFERENCES ig_accounts (id) ON DELETE CASCADE;
RESET lock_timeout;

-- +goose Down
SET lock_timeout = '1s';
ALTER TABLE oauth_states DROP COLUMN ig_account_id;
ALTER TABLE ig_accounts DROP COLUMN page_token_enc, DROP COLUMN page_name, DROP COLUMN page_id;
RESET lock_timeout;
