package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/million-chat/mc/internal/secret"
)

// AccountPauseUntilReconnect is how far ahead an account-wide pause is set
// when only a reconnect can lift it. It lives here because engine imports
// store; engine.AccountPauseUntilReconnect aliases it.
const AccountPauseUntilReconnect = 100 * 365 * 24 * time.Hour

var (
	// ErrNoToken: the account has no stored token.
	ErrNoToken = errors.New("store: account has no token")
	// ErrTokenUnreadable: the stored token cannot be decrypted; the account is
	// flagged and paused until it reconnects.
	ErrTokenUnreadable = errors.New("store: stored token is unreadable")
)

// SaveToken encrypts token and stores it with its expiry (design §9.5).
func SaveToken(ctx context.Context, tx pgx.Tx, box *secret.Box, acct int64, token string, expiresAt time.Time) error {
	tag, err := tx.Exec(ctx, `UPDATE ig_accounts SET token_enc = $2, token_expires_at = $3 WHERE id = $1`,
		acct, box.Seal([]byte(token)), expiresAt)
	if err != nil {
		return fmt.Errorf("store: save token for account %d: %w", acct, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("store: save token: account %d not found", acct)
	}
	return nil
}

// LoadToken returns the decrypted token and its expiry. With no stored token
// it returns ErrNoToken and changes nothing. If decryption fails it, in one
// transaction, sets the account's status to token_unreadable and raises the
// `all` bucket's paused_until to now + AccountPauseUntilReconnect (never
// lowering it), then returns ErrTokenUnreadable.
func LoadToken(ctx context.Context, pool *pgxpool.Pool, box *secret.Box, acct int64, now time.Time) (string, time.Time, error) {
	var enc []byte
	var exp *time.Time
	err := pool.QueryRow(ctx, `SELECT token_enc, token_expires_at FROM ig_accounts WHERE id = $1`, acct).Scan(&enc, &exp)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("store: load token for account %d: %w", acct, err)
	}
	if enc == nil {
		return "", time.Time{}, ErrNoToken
	}
	plain, err := box.Open(enc)
	if err != nil {
		if perr := InTx(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE ig_accounts SET status = 'token_unreadable' WHERE id = $1`, acct); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE rate_buckets SET paused_until = GREATEST(COALESCE(paused_until, $2), $2)
				WHERE ig_account_id = $1 AND limit_kind = 'all'`, acct, now.Add(AccountPauseUntilReconnect))
			return err
		}); perr != nil {
			return "", time.Time{}, fmt.Errorf("store: flag unreadable token for account %d: %w", acct, perr)
		}
		return "", time.Time{}, fmt.Errorf("account %d: %w", acct, ErrTokenUnreadable)
	}
	var out time.Time
	if exp != nil {
		out = *exp
	}
	return string(plain), out, nil
}

// ErrNoPageToken: the account has no Facebook Page token.
var ErrNoPageToken = errors.New("store: account has no page token")

// SavePageToken seals the Page token and stores it with the Page's id and name.
func SavePageToken(ctx context.Context, pool *pgxpool.Pool, box *secret.Box, acct int64, pageID, pageName, token string) error {
	tag, err := pool.Exec(ctx, `UPDATE ig_accounts SET page_id = $2, page_name = $3, page_token_enc = $4 WHERE id = $1`,
		acct, pageID, pageName, box.Seal([]byte(token)))
	if err != nil {
		return fmt.Errorf("store: save page token for account %d: %w", acct, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("store: save page token: account %d not found", acct)
	}
	return nil
}

// LoadPageToken returns the Page id and the decrypted Page token. With no
// Page token it returns ErrNoPageToken. A token that cannot be decrypted is
// cleared (the account keeps sending with its Instagram token) and is also
// ErrNoPageToken.
func LoadPageToken(ctx context.Context, pool *pgxpool.Pool, box *secret.Box, acct int64) (pageID, token string, err error) {
	var id *string
	var enc []byte
	if err := pool.QueryRow(ctx, `SELECT page_id, page_token_enc FROM ig_accounts WHERE id = $1`, acct).Scan(&id, &enc); err != nil {
		return "", "", fmt.Errorf("store: load page token for account %d: %w", acct, err)
	}
	if enc == nil || id == nil || *id == "" {
		return "", "", ErrNoPageToken
	}
	plain, err := box.Open(enc)
	if err != nil {
		if cerr := ClearPageToken(ctx, pool, acct); cerr != nil {
			return "", "", cerr
		}
		return "", "", fmt.Errorf("account %d: page token unreadable, cleared: %w", acct, ErrNoPageToken)
	}
	return *id, string(plain), nil
}

// ClearPageToken removes the account's Page link. Idempotent.
func ClearPageToken(ctx context.Context, pool *pgxpool.Pool, acct int64) error {
	if _, err := pool.Exec(ctx, `UPDATE ig_accounts SET page_id = NULL, page_name = NULL, page_token_enc = NULL WHERE id = $1`, acct); err != nil {
		return fmt.Errorf("store: clear page token for account %d: %w", acct, err)
	}
	return nil
}
