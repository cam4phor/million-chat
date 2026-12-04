package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/store"
)

// Pause, Resume and Unpublish (design §4.1 item 15, §8.5; R36). Each locks
// the workflow row FOR UPDATE and changes its runs in the same transaction.
// Every other path that reads the workflow's status to place a run (T2,
// Enqueue, T4a, Finish) reads it FOR SHARE, so it waits for the operation and
// no run can slip in Queued after a pause's sweep.
//
// The run updates use FOR UPDATE SKIP LOCKED: a run locked by another
// transaction is never waited for (that would deadlock with a holder that
// next reads the workflow FOR SHARE). Such a holder re-reads the status after
// the operation commits and acts on it itself; the clock is not needed, as
// no SQL or run write here depends on time.
//
// A repeat call, or a call on a workflow in another state, changes nothing.

// Pause sets the workflow paused and moves its Queued runs to Held, keeping
// created_at and due_at. Dispatched and Calling runs are left: their next
// enqueue goes Held (S19). Waiting runs stay Waiting (S20).
func Pause(ctx context.Context, pool *pgxpool.Pool, _ clock.Clock, workflowID int64) error {
	return changeWorkflow(ctx, pool, workflowID, "active", "paused", `
		UPDATE runs SET state = 'Held' WHERE id IN (
			SELECT id FROM runs WHERE workflow_id = $1 AND state = 'Queued' FOR UPDATE SKIP LOCKED)`)
}

// Resume sets a paused workflow active and moves its Held runs to Queued,
// keeping created_at and due_at: arrival order and place are kept, and a
// deadline that passed meanwhile is the sweeper's job.
func Resume(ctx context.Context, pool *pgxpool.Pool, _ clock.Clock, workflowID int64) error {
	return changeWorkflow(ctx, pool, workflowID, "paused", "active", `
		UPDATE runs SET state = 'Queued' WHERE id IN (
			SELECT id FROM runs WHERE workflow_id = $1 AND state = 'Held' FOR UPDATE SKIP LOCKED)`)
}

// Unpublish sets the workflow unpublished and expires every run that is not
// Done, Failed, Expired or Calling, with expired_by 'unpublish'. A Calling
// run's T4b records its row and then expires it (Finish).
func Unpublish(ctx context.Context, pool *pgxpool.Pool, _ clock.Clock, workflowID int64) error {
	return changeWorkflow(ctx, pool, workflowID, "", "unpublished", `
		UPDATE runs SET state = 'Expired', expired_by = 'unpublish' WHERE id IN (
			SELECT id FROM runs WHERE workflow_id = $1
				AND state NOT IN ('Done', 'Failed', 'Expired', 'Calling') FOR UPDATE SKIP LOCKED)`)
}

// changeWorkflow moves the workflow from status `from` ("" = any other than
// `to`) to `to` and then runs sweep, all in one transaction with the workflow
// locked. If the workflow is not in `from`, nothing changes.
func changeWorkflow(ctx context.Context, pool *pgxpool.Pool, id int64, from, to, sweep string) error {
	return store.InTx(ctx, pool, func(tx pgx.Tx) error {
		var status string
		err := tx.QueryRow(ctx, `SELECT status FROM workflows WHERE id = $1 FOR UPDATE`, id).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("workflow %d: not found", id)
		}
		if err != nil {
			return fmt.Errorf("workflow %d: lock: %w", id, err)
		}
		if status == to || (from != "" && status != from) {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE workflows SET status = $2 WHERE id = $1`, id, to); err != nil {
			return fmt.Errorf("workflow %d: set %s: %w", id, to, err)
		}
		if _, err := tx.Exec(ctx, sweep, id); err != nil {
			return fmt.Errorf("workflow %d: runs for %s: %w", id, to, err)
		}
		return nil
	})
}
