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
	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/store"
)

// LockSweeper is the advisory lock kind of the sweeper (R32d).
const LockSweeper = "sweeper"

// Sweep is the sweeper (design §8.5, R32). It runs every minute under the
// advisory lock, so one replica sweeps at a time, and does three things:
//
//   - a run Dispatched for more than 2 minutes (the job never started the
//     call) goes back to Queued with attempt + 1, its place kept;
//   - a run Calling for more than 2 minutes (the worker died during the call)
//     gets the outcome of a timeout, from meta.Classify: Retry for a
//     private-reply greeting or a read call, Check for a DM greeting not yet
//     re-sent, otherwise Uncertain (the run Failed);
//   - a run Queued, Held or Waiting past its step's deadline gets the step's
//     last-column rule (engine.ApplyDeadlineRule).
//
// Each run is handled in its own transaction with its row locked and its
// state checked again, so a run that moved meanwhile is left alone. One run's
// error is logged and the others still go.
func Sweep(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock) error {
	_, err := WithAdvisoryLock(ctx, pool, LockSweeper, func(pgx.Tx) error {
		now := clk.Now()
		stuck := now.Add(-engine.StuckAfter)
		return errors.Join(
			sweepEach(ctx, pool, `state = 'Dispatched' AND COALESCE(dispatched_at, created_at) <= $1`, stuck,
				func(tx pgx.Tx, r *model.Run) error { return requeueDispatched(ctx, tx, r, stuck) }),
			sweepEach(ctx, pool, `state = 'Calling' AND call_started_at <= $1`, stuck,
				func(tx pgx.Tx, r *model.Run) error { return endCalling(ctx, tx, clk, r, stuck) }),
			sweepDeadlines(ctx, pool, clk),
		)
	})
	return err
}

// sweepEach runs fn on every run matching where (one placeholder, arg), each
// in its own transaction. fn gets the run locked, and must check that it
// still matches.
func sweepEach(ctx context.Context, pool *pgxpool.Pool, where string, arg time.Time, fn func(pgx.Tx, *model.Run) error) error {
	ids, err := runIDs(ctx, pool, where, arg)
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		err := store.InTx(ctx, pool, func(tx pgx.Tx) error {
			r, err := engine.LockRun(ctx, tx, `id = $1`, id)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil // deleted meanwhile
			}
			if err != nil {
				return err
			}
			return fn(tx, r)
		})
		if err != nil {
			slog.Error("sweep: run failed", "run", id, "err", err)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func runIDs(ctx context.Context, pool *pgxpool.Pool, where string, args ...any) ([]int64, error) {
	rows, err := pool.Query(ctx, `SELECT id FROM runs WHERE `+where+` ORDER BY created_at, id`, args...)
	if err != nil {
		return nil, fmt.Errorf("sweep: list runs: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("sweep: list runs: %w", err)
	}
	return ids, nil
}

// requeueDispatched is bullet 2 of §8.5: attempt + 1 (a late job then does
// nothing) and back to Queued; created_at and due_at keep the place.
func requeueDispatched(ctx context.Context, tx pgx.Tx, r *model.Run, stuck time.Time) error {
	if r.State != model.StateDispatched {
		return nil
	}
	tag, err := tx.Exec(ctx, `UPDATE runs SET state = 'Queued', attempt = attempt + 1, dispatched_at = NULL
		WHERE id = $1 AND COALESCE(dispatched_at, created_at) <= $2`, r.ID, stuck)
	if err != nil {
		return fmt.Errorf("sweep: requeue run %d: %w", r.ID, err)
	}
	if tag.RowsAffected() > 0 {
		slog.Warn("sweep: dispatched run never started; requeued", "run", r.ID, "step", r.Step)
	}
	return nil
}

// endCalling is bullet 3 of §8.5: the call's result is lost, so it counts as
// a timeout and engine.Apply writes the ledger row and the outcome.
func endCalling(ctx context.Context, tx pgx.Tx, clk clock.Clock, r *model.Run, stuck time.Time) error {
	if r.State != model.StateCalling || r.CallStartedAt == nil || r.CallStartedAt.After(stuck) {
		return nil
	}
	o := meta.Classify(r.Step, r.LimitKind == model.LimitSendAPI, r.GreetingResent, &meta.GraphError{})
	slog.Warn("sweep: call never finished", "run", r.ID, "step", r.Step, "outcome", o.Kind)
	return engine.Apply(ctx, tx, clk, r, o)
}

// sweepDeadlines is bullet 1 of §8.5: runs Queued, Held or Waiting whose
// step deadline has passed.
func sweepDeadlines(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock) error {
	now := clk.Now()
	ids, err := runIDs(ctx, pool, `state IN ('Queued', 'Held', 'Waiting')`)
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		err := store.InTx(ctx, pool, func(tx pgx.Tx) error {
			r, err := engine.LockRun(ctx, tx, `id = $1 AND state IN ('Queued', 'Held', 'Waiting')`, id)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil // moved on meanwhile
			}
			if err != nil {
				return err
			}
			var window, commented *time.Time
			err = tx.QueryRow(ctx, `SELECT c.window_until, (SELECT commented_at FROM comments WHERE comment_id = $2)
				FROM contacts c WHERE c.id = $1`, r.ContactID, r.CommentID).Scan(&window, &commented)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil // contact deleted; the deletion removes the run
			}
			if err != nil {
				return fmt.Errorf("sweep: contact of run %d: %w", r.ID, err)
			}
			var commentedAt time.Time
			if commented != nil {
				commentedAt = *commented
				r.CommentedAt = commented
			}
			if engine.Deadline(r.Step, *r, model.Contact{WindowUntil: window}, commentedAt).After(now) {
				return nil
			}
			return engine.ApplyDeadlineRule(ctx, tx, clk, r)
		})
		if err != nil {
			slog.Error("sweep: run failed", "run", id, "err", err)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
