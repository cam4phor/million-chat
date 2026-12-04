package dispatch_test

import (
	"context"
	"testing"

	"github.com/million-chat/mc/internal/dispatch"
	"github.com/million-chat/mc/internal/store/storetest"
)

// TestWithSessionLock_SecondCallerSkips: while one caller runs fn under the
// session lock, a second caller does not run fn (ran=false). No transaction is
// open while fn runs: fn opens and commits its own.
func TestWithSessionLock_SecondCallerSkips(t *testing.T) {
	pool := storetest.FreshDB(t)
	ctx := context.Background()
	const kind = "lock_test"

	entered, release := make(chan struct{}), make(chan struct{})
	type result struct {
		ran     bool
		err     error
		openTxs int
	}
	first, second := make(chan result, 1), make(chan result, 1)

	go func() {
		var openTxs int
		ran, err := dispatch.WithSessionLock(ctx, pool, kind, func(ctx context.Context) error {
			// Sessions of this database idle inside a transaction: the
			// lock's own session must not be one.
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
				WHERE datname = current_database() AND xact_start IS NOT NULL AND pid <> pg_backend_pid()`).
				Scan(&openTxs); err != nil {
				return err
			}
			tx, err := pool.Begin(ctx)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `SELECT 1`); err != nil {
				return err
			}
			if err := tx.Commit(ctx); err != nil {
				return err
			}
			close(entered)
			<-release
			return nil
		})
		first <- result{ran, err, openTxs}
	}()

	<-entered
	go func() {
		ran, err := dispatch.WithSessionLock(ctx, pool, kind, func(context.Context) error {
			t.Error("second caller ran fn while the lock was held")
			return nil
		})
		second <- result{ran: ran, err: err}
	}()
	r2 := <-second
	close(release)
	r1 := <-first

	if r1.err != nil || !r1.ran {
		t.Fatalf("first: ran = %v, err = %v; want ran", r1.ran, r1.err)
	}
	if r1.openTxs != 0 {
		t.Fatalf("first: %d other sessions in a transaction while fn ran, want 0", r1.openTxs)
	}
	if r2.err != nil || r2.ran {
		t.Fatalf("second: ran = %v, err = %v; want skipped", r2.ran, r2.err)
	}

	// The lock was released and its connection returned: a later caller runs.
	ran, err := dispatch.WithSessionLock(ctx, pool, kind, func(context.Context) error { return nil })
	if err != nil || !ran {
		t.Fatalf("third: ran = %v, err = %v; want ran", ran, err)
	}
}
