// Package dispatch holds the dispatcher (T3, design §8.6): it releases
// Queued runs at each bucket's rate and keeps the greeting ramp.
package dispatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/million-chat/mc/internal/store"
)

// LockDispatcher is the advisory lock kind of the dispatcher tick (R28c).
const LockDispatcher = "dispatcher"

// LockRetention is the advisory lock kind of the hourly retention job.
const LockRetention = "retention"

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

// unlockTimeout bounds the unlock, which runs even when ctx is cancelled.
const unlockTimeout = 5 * time.Second

// WithSessionLock runs fn once no other replica holds the lock for kind
// (design §5.3), with no transaction open while fn runs (R39): fn may make
// Meta calls and opens its own transactions. It takes pg_try_advisory_lock on
// a connection it keeps out of the pool until fn returns, then unlocks and
// releases it. If another session holds the lock, fn does not run and ran is
// false. If the unlock fails, the connection is closed, which ends the
// session and with it the lock.
func WithSessionLock(ctx context.Context, pool *pgxpool.Pool, kind string, fn func(context.Context) error) (ran bool, err error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return false, fmt.Errorf("dispatch: session lock %s: acquire: %w", kind, err)
	}
	defer conn.Release()
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext($1))`, kind).Scan(&ran); err != nil {
		return false, fmt.Errorf("dispatch: session lock %s: %w", kind, err)
	}
	if !ran {
		return false, nil
	}
	defer func() {
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unlockTimeout)
		defer cancel()
		var unlocked bool
		uerr := conn.QueryRow(uctx, `SELECT pg_advisory_unlock(hashtext($1))`, kind).Scan(&unlocked)
		if uerr == nil && !unlocked {
			uerr = errors.New("lock was not held")
		}
		if uerr != nil {
			slog.Error("dispatch: session unlock failed; closing the connection", "kind", kind, "err", uerr)
			_ = conn.Conn().Close(uctx)
			err = errors.Join(err, fmt.Errorf("dispatch: session unlock %s: %w", kind, uerr))
		}
	}()
	return true, fn(ctx)
}
