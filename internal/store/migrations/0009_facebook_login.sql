-- +goose Up
SET lock_timeout = '1s';
-- An account is connected with Instagram Login (token_enc is an Instagram
-- token for graph.instagram.com) or with Facebook Login (token_enc is the
-- linked Page's token for graph.facebook.com, with no expiry). Additive only.
ALTER TABLE ig_accounts
    ADD COLUMN login_kind text NOT NULL DEFAULT 'instagram' CHECK (login_kind IN ('instagram', 'facebook'));
-- A Facebook Login state; ig_account_id is set only when it links a Page to
-- an Instagram Login account. Each callback accepts only its own kind.
ALTER TABLE oauth_states
    ADD COLUMN facebook boolean NOT NULL DEFAULT false;
UPDATE oauth_states SET facebook = true WHERE ig_account_id IS NOT NULL;
RESET lock_timeout;

-- +goose Down
SET lock_timeout = '1s';
ALTER TABLE oauth_states DROP COLUMN facebook;
ALTER TABLE ig_accounts DROP COLUMN login_kind;
RESET lock_timeout;
