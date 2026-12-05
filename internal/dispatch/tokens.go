package dispatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/secret"
	"github.com/million-chat/mc/internal/store"
)

// LockTokens is the advisory lock kind of the token refresh.
const LockTokens = "tokens"

// refreshWithin: a token that expires within this is refreshed (design §9.5).
const refreshWithin = 7 * 24 * time.Hour

// codeTokenExpired is Graph's code for an expired or invalid access token.
const codeTokenExpired = 190

// RefreshTokens is the 6-hourly refresh of design §9.5, one replica at a time
// under a session lock, with no transaction open during a Meta call (R39).
// Candidates are the active or unsubscribed accounts with a token that
// expires within 7 days, listed in one short query. For each: LoadToken (which
// flags an unreadable token itself), RefreshToken, then SaveToken in its own
// transaction. A Graph code 190 sets the account to token_expired and raises
// its `all` pause until reconnect. Any other error is logged and the account
// is tried again at the next run; the errors are joined, not fatal to the
// other accounts.
func RefreshTokens(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock, acc meta.Accounts, box *secret.Box) error {
	var errs []error
	_, err := WithSessionLock(ctx, pool, LockTokens, func(ctx context.Context) error {
		now := clk.Now()
		rows, err := pool.Query(ctx, `SELECT id FROM ig_accounts
			WHERE status IN ('active', 'unsubscribed') AND token_enc IS NOT NULL AND token_expires_at < $1
			ORDER BY id`, now.Add(refreshWithin))
		if err != nil {
			return fmt.Errorf("tokens: list accounts: %w", err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return fmt.Errorf("tokens: list accounts: %w", err)
		}
		for _, id := range ids {
			if err := refreshAccount(ctx, pool, clk, acc, box, id); err != nil {
				slog.Error("tokens: refresh failed", "account", id, "err", err)
				errs = append(errs, fmt.Errorf("account %d: %w", id, err))
			}
		}
		return nil
	})
	return errors.Join(append(errs, err)...)
}

func refreshAccount(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock, acc meta.Accounts, box *secret.Box, id int64) error {
	token, _, err := store.LoadToken(ctx, pool, box, id, clk.Now())
	if err != nil {
		return err // ErrTokenUnreadable: LoadToken already flagged and paused the account
	}
	grant, err := acc.RefreshToken(ctx, token)
	if err != nil {
		var ge *meta.GraphError
		if errors.As(err, &ge) && ge.Code == codeTokenExpired {
			return expireToken(ctx, pool, clk, id)
		}
		return fmt.Errorf("refresh: %w", err)
	}
	return store.InTx(ctx, pool, func(tx pgx.Tx) error {
		return store.SaveToken(ctx, tx, box, id, grant.Token, grant.ExpiresAt)
	})
}

// expireToken marks the account token_expired and raises its `all` pause to
// now + AccountPauseUntilReconnect, never lowering it, in one transaction.
func expireToken(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock, id int64) error {
	until := clk.Now().Add(store.AccountPauseUntilReconnect)
	slog.Warn("tokens: token expired; account paused until reconnect", "account", id)
	return store.InTx(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE ig_accounts SET status = 'token_expired' WHERE id = $1`, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE rate_buckets SET paused_until = GREATEST(COALESCE(paused_until, $2), $2)
			WHERE ig_account_id = $1 AND limit_kind = 'all'`, id, until)
		return err
	})
}
