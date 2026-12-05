package dispatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/store"
)

// Tick is one dispatcher tick (T3, design §8.6). It rolls ended bucket hours
// (RampHour), finds the buckets with due Queued runs that no pause covers,
// and releases each bucket's runs in its own transaction, so one bucket's
// error is logged and the others still run. Buckets are visited in next_slot
// order: the one that released longest ago goes first, which takes accounts
// round-robin. Each account may have max(1, stepWorkers ÷ accounts with due
// runs) runs Dispatched or Calling (§3.2).
//
// Production calls Dispatch, which adds the advisory lock. riv only inserts
// step jobs, inside the release transaction.
func Tick(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock, riv *river.Client[pgx.Tx], stepWorkers int) error {
	if err := store.InTx(ctx, pool, func(tx pgx.Tx) error { return RampHour(ctx, tx, clk) }); err != nil {
		return err
	}
	buckets, err := dueBuckets(ctx, pool, clk)
	if err != nil {
		return err
	}
	accounts := map[int64]bool{}
	for _, b := range buckets {
		accounts[b.acct] = true
	}
	share := max(1, stepWorkers/max(1, len(accounts)))

	var errs []error
	for _, b := range buckets {
		if err := release(ctx, pool, clk, riv, b, share); err != nil {
			slog.Error("dispatch: bucket failed", "account", b.acct, "limit_kind", b.kind, "err", err)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

type bucketKey struct {
	acct int64
	kind model.LimitKind
}

// dueBuckets is step 1 of §8.6: buckets with due Queued runs and no future
// paused_until on the bucket or on the account's `all` row.
func dueBuckets(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock) ([]bucketKey, error) {
	rows, err := pool.Query(ctx, `
		SELECT b.ig_account_id, b.limit_kind FROM rate_buckets b
		WHERE b.limit_kind <> 'all'
		  AND (EXISTS (SELECT 1 FROM runs r WHERE r.ig_account_id = b.ig_account_id AND r.limit_kind = b.limit_kind
		               AND r.state = 'Queued' AND r.due_at <= $1)
		       OR (b.limit_kind = 'comment_reply' AND EXISTS (SELECT 1 FROM public_reply_queue q
		               WHERE q.ig_account_id = b.ig_account_id AND q.dispatched_at IS NULL)))
		  AND NOT EXISTS (SELECT 1 FROM rate_buckets p WHERE p.ig_account_id = b.ig_account_id
		                  AND p.limit_kind IN (b.limit_kind, 'all') AND p.paused_until > $1)
		ORDER BY b.next_slot, b.ig_account_id, b.limit_kind`, clk.Now())
	if err != nil {
		return nil, fmt.Errorf("dispatch: due buckets: %w", err)
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (bucketKey, error) {
		var k bucketKey
		err := row.Scan(&k.acct, &k.kind)
		return k, err
	})
	if err != nil {
		return nil, fmt.Errorf("dispatch: due buckets: %w", err)
	}
	return keys, nil
}

// Dispatch is Tick under the dispatcher's advisory lock, so one replica ticks
// at a time (§5.3); on any other replica it returns at once. Like Sweep and
// CheckSubscriptions, the lock is taken here and nowhere else.
func Dispatch(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock, riv *river.Client[pgx.Tx], stepWorkers int) error {
	_, err := WithAdvisoryLock(ctx, pool, LockDispatcher, func(pgx.Tx) error {
		return Tick(ctx, pool, clk, riv, stepWorkers)
	})
	return err
}
