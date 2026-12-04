package dispatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/ingest"
	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/store"
)

// LockSubscription is the advisory lock kind of the subscription check.
const LockSubscription = "subscription"

const (
	// backfillAfter: a last_subscribed_ok older than this means an earlier
	// check did not see the account subscribed (or its backfill failed), so
	// the gap is backfilled even if this check finds it subscribed (R42).
	backfillAfter = 90 * time.Minute
	// backfillLead: Meta unsubscribes after 1 h of webhook failures, so the
	// gap may have begun that long before last_subscribed_ok.
	backfillLead = time.Hour
)

// CheckSubscriptions is the hourly check of design §8.8, one replica at a
// time: a session lock (WithSessionLock) is held for the whole check, with no
// transaction open (R39). For each account it resubscribes if the app
// dropped, backfills the comments of the gap through ingest.StoreComment, and
// records last_subscribed_ok. Each account has its own transaction and its errors are
// joined, not fatal to the others. The app-level webhook subscription is not
// read (open in design §12.2, not in meta.Meta).
func CheckSubscriptions(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock, m meta.Meta, riv *river.Client[pgx.Tx]) error {
	var errs []error
	_, err := WithSessionLock(ctx, pool, LockSubscription, func(ctx context.Context) error {
		ids, err := accountIDs(ctx, pool)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := checkAccount(ctx, pool, clk, m, riv, id); err != nil {
				slog.Error("subscription: account check failed", "account", id, "err", err)
				errs = append(errs, fmt.Errorf("account %d: %w", id, err))
			}
		}
		return nil
	})
	return errors.Join(append(errs, err)...)
}

// accountIDs lists the accounts to check: active ones, and unsubscribed ones
// whose Subscribe failed at connect (the same set RefreshTokens uses). Closed
// accounts (disconnected, deauthorized, token_expired, token_unreadable) are
// never resubscribed.
func accountIDs(ctx context.Context, pool *pgxpool.Pool) ([]int64, error) {
	rows, err := pool.Query(ctx, `SELECT id FROM ig_accounts WHERE status IN ('active', 'unsubscribed') ORDER BY id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// checkAccount makes every Meta call with no transaction open (the session
// lock holds no transaction), collects the gap's
// comments in memory, then stores them and sets last_subscribed_ok in one
// short transaction. A failed call writes nothing; the next check retries.
func checkAccount(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock, m meta.Meta, riv *river.Client[pgx.Tx], acct int64) error {
	now := clk.Now()
	var last *time.Time
	if err := pool.QueryRow(ctx, `SELECT last_subscribed_ok FROM ig_accounts WHERE id = $1`, acct).Scan(&last); err != nil {
		return err
	}
	subscribed, err := m.SubscribedApps(ctx, acct)
	if err != nil {
		return fmt.Errorf("subscribed_apps: %w", err)
	}
	if !subscribed {
		if err := m.Subscribe(ctx, acct); err != nil {
			return fmt.Errorf("subscribe: %w", err)
		}
	}
	// R42: backfill after this check's resubscribe (the normal hourly case:
	// last_subscribed_ok is ~1 h old), or when an earlier check failed.
	var comments []meta.Comment
	if last != nil && (!subscribed || last.Before(now.Add(-backfillAfter))) {
		if comments, err = listGap(ctx, pool, m, acct, last.Add(-backfillLead)); err != nil {
			return err
		}
	}
	return store.InTx(ctx, pool, func(tx pgx.Tx) error {
		for _, c := range comments {
			if err := ingest.StoreComment(ctx, tx, riv, acct, c, now); err != nil {
				return fmt.Errorf("store comment %s: %w", c.ID, err)
			}
		}
		// Subscribed now (or already): an account that connect left
		// unsubscribed is active again. A status changed meanwhile (a
		// disconnect) is left alone.
		_, err := tx.Exec(ctx, `UPDATE ig_accounts SET last_subscribed_ok = $2,
			status = CASE WHEN status = 'unsubscribed' THEN 'active' ELSE status END WHERE id = $1`, acct, now)
		return err
	})
}

// listGap lists the comments Meta has since, for every active or paused
// workflow's media of acct.
func listGap(ctx context.Context, pool *pgxpool.Pool, m meta.Meta, acct int64, since time.Time) ([]meta.Comment, error) {
	rows, err := pool.Query(ctx, `SELECT media_id FROM workflows
		WHERE ig_account_id = $1 AND status IN ('active', 'paused') ORDER BY id`, acct)
	if err != nil {
		return nil, err
	}
	media, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	var all []meta.Comment
	for _, mediaID := range media {
		comments, err := m.ListComments(ctx, acct, mediaID, since)
		if err != nil {
			return nil, fmt.Errorf("list_comments %s: %w", mediaID, err)
		}
		all = append(all, comments...)
	}
	return all, nil
}
