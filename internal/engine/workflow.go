package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/store"
)

// Pause, Resume and Unpublish (design §4.1 item 15, §8.5; R36, R37). Each
// runs in two transactions:
//
//  1. lock the workflow row FOR UPDATE and set its status, then commit (the
//     set is skipped if the status is already the target; if the workflow is
//     in neither the state the operation leaves nor the target, the call
//     stops here);
//  2. take the workflow FOR SHARE, check the status is still the target (if
//     not, a newer operation owns the runs and this one stops), then update
//     the runs with plain FOR UPDATE, waiting for any run lock.
//
// Every other path that reads the workflow's status to place a run (T2,
// Enqueue, T4a, Finish) reads it FOR SHARE, so after step 1 commits it sees
// the new status. A run locked by a holder that then reads the status is
// therefore handled by the holder or, once the holder commits, by step 2;
// no run is skipped. FOR SHARE in step 2 never conflicts with those readers,
// so step 2 cannot deadlock with them; a deadlock or serialization failure
// from other row locks is retried (up to 3 times). The clock is not needed:
// no write here depends on time.
//
// A repeat call re-runs step 2, so it finishes the job if a crash came
// between the two transactions; with no run left to move it changes nothing.
// A call on a workflow in another state changes nothing.

// Pause sets the workflow paused and moves its Queued runs to Held, keeping
// created_at and due_at. Dispatched and Calling runs are left: their next
// enqueue goes Held (S19). Waiting runs stay Waiting (S20).
func Pause(ctx context.Context, pool *pgxpool.Pool, _ clock.Clock, workflowID int64) error {
	return changeWorkflow(ctx, pool, workflowID, "active", "paused", `
		UPDATE runs SET state = 'Held' WHERE id IN (
			SELECT id FROM runs WHERE workflow_id = $1 AND state = 'Queued' FOR UPDATE)`)
}

// Resume sets a paused workflow active and moves its Held runs to Queued,
// keeping created_at and due_at: arrival order and place are kept, and a
// deadline that passed meanwhile is the sweeper's job.
func Resume(ctx context.Context, pool *pgxpool.Pool, _ clock.Clock, workflowID int64) error {
	return changeWorkflow(ctx, pool, workflowID, "paused", "active", `
		UPDATE runs SET state = 'Queued' WHERE id IN (
			SELECT id FROM runs WHERE workflow_id = $1 AND state = 'Held' FOR UPDATE)`)
}

// Unpublish sets the workflow unpublished and expires every run that is not
// Done, Failed, Expired or Calling, with expired_by 'unpublish'. A Calling
// run's T4b records its row and then expires it (Finish).
func Unpublish(ctx context.Context, pool *pgxpool.Pool, _ clock.Clock, workflowID int64) error {
	return changeWorkflow(ctx, pool, workflowID, "", "unpublished", `
		UPDATE runs SET state = 'Expired', expired_by = 'unpublish' WHERE id IN (
			SELECT id FROM runs WHERE workflow_id = $1
				AND state NOT IN ('Done', 'Failed', 'Expired', 'Calling') FOR UPDATE)`)
}

// ReopenUnpublishedRuns is part of publishing a workflow that was unpublished
// (R57), in the publish transaction: its runs Expired by unpublish become
// Expired by deadline, so a later comment restarts them under the T2 and
// advance rules as for any run whose deadline passed. The caller holds the
// workflow row FOR UPDATE.
func ReopenUnpublishedRuns(ctx context.Context, tx pgx.Tx, workflowID int64) error {
	if _, err := tx.Exec(ctx, `UPDATE runs SET expired_by = 'deadline'
		WHERE workflow_id = $1 AND state = 'Expired' AND expired_by = 'unpublish'`, workflowID); err != nil {
		return fmt.Errorf("workflow %d: reopen runs: %w", workflowID, err)
	}
	return nil
}

// changeWorkflow moves the workflow from status `from` ("" = any other than
// `to`) to `to` (transaction 1), then runs sweep on its runs (transaction 2).
func changeWorkflow(ctx context.Context, pool *pgxpool.Pool, id int64, from, to, sweep string) error {
	var proceed bool
	err := store.InTx(ctx, pool, func(tx pgx.Tx) error {
		var status string
		err := tx.QueryRow(ctx, `SELECT status FROM workflows WHERE id = $1 FOR UPDATE`, id).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("workflow %d: not found", id)
		}
		if err != nil {
			return fmt.Errorf("workflow %d: lock: %w", id, err)
		}
		if status == to {
			proceed = true // already set: step 2 may still have runs to move
			return nil
		}
		if from != "" && status != from {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE workflows SET status = $2 WHERE id = $1`, id, to); err != nil {
			return fmt.Errorf("workflow %d: set %s: %w", id, to, err)
		}
		proceed = true
		return nil
	})
	if err != nil || !proceed {
		return err
	}
	for attempt := 1; ; attempt++ {
		err = store.InTx(ctx, pool, func(tx pgx.Tx) error {
			var status string
			if err := tx.QueryRow(ctx, `SELECT status FROM workflows WHERE id = $1 FOR SHARE`, id).Scan(&status); err != nil {
				return fmt.Errorf("workflow %d: share: %w", id, err)
			}
			if status != to {
				return nil // a newer operation owns the runs
			}
			if _, err := tx.Exec(ctx, sweep, id); err != nil {
				return fmt.Errorf("workflow %d: runs for %s: %w", id, to, err)
			}
			return nil
		})
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && (pgErr.Code == "40P01" || pgErr.Code == "40001") && attempt < maxSweepAttempts {
			continue
		}
		return err
	}
}

const maxSweepAttempts = 4 // the first try and 3 retries
