package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/model"
)

// Enqueue moves r to step (design §8.4 "Entering a step"). It picks the
// step's row, sets limit_kind and due_at = now, and sets state Held if the
// workflow is paused, Queued otherwise. For public_reply and follow_check it
// first checks the bucket: if the next free slot is after the deadline, the
// step's last-column rule applies at once. created_at is never changed.
//
// The status read is FOR SHARE (R36): it waits for a Pause, Resume or
// Unpublish in progress. An unpublished workflow ends the run Expired
// ('unpublish') instead.
//
// The caller holds the run row lock and the transaction; Enqueue writes the
// run row itself and updates r to match.
func Enqueue(ctx context.Context, tx pgx.Tx, clk clock.Clock, r *model.Run, step model.Step) error {
	for {
		now := clk.Now()

		var windowUntil *time.Time
		if err := tx.QueryRow(ctx, `SELECT window_until FROM contacts WHERE id = $1`, r.ContactID).Scan(&windowUntil); err != nil {
			return fmt.Errorf("enqueue: contact %d: %w", r.ContactID, err)
		}
		var status string
		if err := tx.QueryRow(ctx, `SELECT status FROM workflows WHERE id = $1 FOR SHARE`, r.WorkflowID).Scan(&status); err != nil {
			return fmt.Errorf("enqueue: workflow %d: %w", r.WorkflowID, err)
		}
		if status == "unpublished" { // R36: nothing enters a step of an unpublished workflow
			return expire(ctx, tx, r, "unpublish")
		}
		contact := model.Contact{ID: r.ContactID, IGAccountID: r.IGAccountID, WindowUntil: windowUntil}

		row := Row(step, windowUntil != nil && windowUntil.After(now))
		r.Step, r.LimitKind, r.DueAt = step, row.Bucket, now // R7: before Deadline
		r.State = model.StateQueued
		if status == "paused" {
			r.State = model.StateHeld
		}

		if step == model.StepPublicReply || step == model.StepFollowCheck {
			late, err := noSlotInTime(ctx, tx, r, contact, now)
			if err != nil {
				return err
			}
			if late {
				next, err := lastColumn(ctx, tx, r, step, now)
				if err != nil {
					return err
				}
				if next == "" {
					return saveRun(ctx, tx, r)
				}
				step = next
				continue
			}
		}
		return saveRun(ctx, tx, r)
	}
}

// noSlotInTime reports whether the bucket's next free slot, after the runs
// already queued on it, is later than the step's deadline.
func noSlotInTime(ctx context.Context, tx pgx.Tx, r *model.Run, c model.Contact, now time.Time) (bool, error) {
	var nextSlot time.Time
	var rate float64
	err := tx.QueryRow(ctx, `SELECT next_slot, rate FROM rate_buckets WHERE ig_account_id = $1 AND limit_kind = $2`,
		r.IGAccountID, r.LimitKind).Scan(&nextSlot, &rate)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("enqueue: bucket: %w", err)
	}
	var ahead int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM runs
		WHERE ig_account_id = $1 AND limit_kind = $2 AND state = 'Queued' AND id <> $3`,
		r.IGAccountID, r.LimitKind, r.ID).Scan(&ahead); err != nil {
		return false, fmt.Errorf("enqueue: queued count: %w", err)
	}
	free := nextSlot
	if now.After(free) {
		free = now
	}
	if rate > 0 {
		free = free.Add(time.Duration(float64(ahead) * float64(time.Hour) / rate))
	}
	return free.After(Deadline(r.Step, *r, c, time.Time{})), nil
}

// lastColumn applies the step's "no free slot" rule and returns the step to
// enqueue instead. An empty step means the run is Done (state set on r).
func lastColumn(ctx context.Context, tx pgx.Tx, r *model.Run, step model.Step, now time.Time) (model.Step, error) {
	if step == model.StepFollowCheck {
		// No check slot in time: treated as not following.
		next, ok, err := nextFor(ctx, tx, r, model.StepFollowCheck, nil)
		if err != nil || ok {
			return next, err
		}
		r.State = model.StateDone
		return "", nil
	}
	// public_reply: skipped, run continues.
	if _, err := tx.Exec(ctx, `INSERT INTO run_steps (run_id, step, attempt, state, done_at)
		VALUES ($1, $2, $3, 'skipped', $4) ON CONFLICT (run_id, step, attempt) DO NOTHING`,
		r.ID, model.StepPublicReply, r.Attempt, now); err != nil {
		return "", fmt.Errorf("enqueue: ledger: %w", err)
	}
	next, ok := NextStep(r.Steps, model.StepPublicReply, nil)
	if !ok {
		r.State = model.StateDone
		return "", nil
	}
	return next, nil
}

func saveRun(ctx context.Context, tx pgx.Tx, r *model.Run) error {
	if _, err := tx.Exec(ctx, `UPDATE runs SET step = $2, limit_kind = $3, due_at = $4, state = $5 WHERE id = $1`,
		r.ID, r.Step, r.LimitKind, r.DueAt, r.State); err != nil {
		return fmt.Errorf("enqueue: save run %d: %w", r.ID, err)
	}
	return nil
}
