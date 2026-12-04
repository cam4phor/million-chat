// Package dispatch holds the dispatcher (T3, design §8.6): it releases
// Queued runs at each bucket's rate and keeps the greeting ramp.
package dispatch

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/million-chat/mc/internal/store"
)

// LockDispatcher is the advisory lock kind of the dispatcher tick (R28c).
const LockDispatcher = "dispatcher"

// WithAdvisoryLock runs fn once no other replica holds the lock for kind
// (design §5.3). It takes pg_try_advisory_xact_lock in a transaction that is
// open for the whole of fn, so the lock is released when fn returns. If
// another session holds the lock, fn does not run and ran is false.
func WithAdvisoryLock(ctx context.Context, pool *pgxpool.Pool, kind string, fn func(pgx.Tx) error) (ran bool, err error) {
	err = store.InTx(ctx, pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtext($1))`, kind).Scan(&ran); err != nil {
			return fmt.Errorf("dispatch: advisory lock %s: %w", kind, err)
		}
		if !ran {
			return nil
		}
		return fn(tx)
	})
	return ran, err
}
