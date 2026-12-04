package engine

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/model"
)

// Event is what reached a run from the person: a tap on a button for Step
// ("tap"), a DM keyword ("dm") or a reel-picker card tap ("picker"). Step is
// only used for taps.
type Event struct {
	Kind string // "tap" | "dm" | "picker"
	Step model.Step
}

// Advance applies the design §8.4 `advance` table, rows in order. The caller
// holds the run row lock and the transaction, and has already updated the
// contact's window. It reports whether the run changed; row 5 (anything else)
// changes nothing and is logged.
func Advance(ctx context.Context, tx pgx.Tx, clk clock.Clock, r *model.Run, ev Event) (changed bool, err error) {
	now := clk.Now()
	notUnpublished := r.ExpiredBy != "unpublish"

	// Row 1: a tap for the run's current step proves that step was delivered.
	if ev.Kind == "tap" && ev.Step == r.Step {
		switch r.State {
		case model.StateQueued, model.StateHeld, model.StateDispatched, model.StateCalling, model.StateWaiting,
			model.StateFailed, model.StateExpired:
			if r.State != model.StateExpired || notUnpublished {
				if err := recordSent(ctx, tx, r, now); err != nil {
					return false, err
				}
				if err := newAttempt(ctx, tx, r, nil); err != nil {
					return false, err
				}
				return true, enqueueNext(ctx, tx, clk, r, r.Step)
			}
		}
	}

	if ev.Kind == "dm" || ev.Kind == "picker" {
		switch {
		// Row 2: the greeting still in line moves to the Send API row.
		case (r.State == model.StateQueued || r.State == model.StateHeld) && r.Step == model.StepGreeting:
			open, err := windowOpen(ctx, tx, r.ContactID, now)
			if err != nil {
				return false, err
			}
			if open {
				return true, Enqueue(ctx, tx, clk, r, model.StepGreeting)
			}

		// Row 3: the DM answers the step the run waits on.
		case r.State == model.StateWaiting:
			return true, enqueueNext(ctx, tx, clk, r, r.Step)

		// Row 4: a new attempt at the first step after the greeting. A
		// greeting-only workflow has no such step: row 5, and a later comment
		// still restarts the run (T2).
		case r.State == model.StateFailed || (r.State == model.StateExpired && notUnpublished):
			sent, err := LinkSent(ctx, tx, r.ID)
			if err != nil {
				return false, err
			}
			live, err := LiveSteps(ctx, tx, r.WorkflowID) // R60
			if err != nil {
				return false, err
			}
			if _, hasStep := AfterGreeting(live); !sent && hasStep {
				if err := SetSteps(ctx, tx, r, live); err != nil {
					return false, err
				}
				if err := newAttempt(ctx, tx, r, &now); err != nil {
					return false, err
				}
				return true, EnterAfterGreeting(ctx, tx, clk, r)
			}
		}
	}

	// Row 5: anything else.
	slog.Info("advance: no change", "run_id", r.ID, "event", ev.Kind, "event_step", ev.Step,
		"state", r.State, "step", r.Step, "expired_by", r.ExpiredBy)
	return false, nil
}

// AfterGreeting is the first step after the greeting: where a DM-origin run
// starts (§8.2). Without a greeting it is the first step. false means there
// is no such step.
func AfterGreeting(specs []model.StepSpec) (model.Step, bool) {
	for _, s := range specs {
		if s.Kind == string(model.StepGreeting) {
			return NextStep(specs, model.StepGreeting, nil)
		}
	}
	return FirstStep(specs)
}

// EnterAfterGreeting enqueues the run's first step after the greeting, or
// marks it Done if there is none. The caller holds the run row lock.
func EnterAfterGreeting(ctx context.Context, tx pgx.Tx, clk clock.Clock, r *model.Run) error {
	step, ok := AfterGreeting(r.Steps)
	if !ok {
		return markDone(ctx, tx, r)
	}
	return Enqueue(ctx, tx, clk, r, step)
}

// LinkSent reports whether the run's link step was sent or is uncertain.
func LinkSent(ctx context.Context, tx pgx.Tx, runID int64) (bool, error) {
	var n int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM run_steps WHERE run_id = $1 AND step = 'link'
		AND state IN ('sent', 'uncertain')`, runID).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("advance: link sent %d: %w", runID, err)
	}
	return n > 0, nil
}

// recordSent marks r's current step sent at r's attempt. A Waiting step
// already has a 'sent' row, which keeps its send time; a failed or uncertain
// row becomes sent, since a tap proves delivery.
func recordSent(ctx context.Context, tx pgx.Tx, r *model.Run, now time.Time) error {
	if _, err := tx.Exec(ctx, `INSERT INTO run_steps (run_id, step, attempt, state, done_at)
		VALUES ($1, $2, $3, 'sent', $4)
		ON CONFLICT (run_id, step, attempt) DO UPDATE
		SET state = 'sent', meta_error_code = 0, meta_error_subcode = 0, done_at = EXCLUDED.done_at
		WHERE run_steps.state <> 'sent'`, r.ID, r.Step, r.Attempt, now); err != nil {
		return fmt.Errorf("advance: record %s sent for run %d: %w", r.Step, r.ID, err)
	}
	return nil
}

// LiveSteps returns the workflow's current live steps.
func LiveSteps(ctx context.Context, tx pgx.Tx, workflowID int64) ([]model.StepSpec, error) {
	var steps []model.StepSpec
	if err := tx.QueryRow(ctx, `SELECT live_steps FROM workflows WHERE id = $1`, workflowID).Scan(&steps); err != nil {
		return nil, fmt.Errorf("advance: live steps of workflow %d: %w", workflowID, err)
	}
	return steps, nil
}

// SetSteps gives the run a fresh copy of steps (R60). A restart of a Failed or
// Expired run is a new run for the person, so it takes the workflow's current
// live steps; runs in progress keep their own copy (§4.1 item 6).
func SetSteps(ctx context.Context, tx pgx.Tx, r *model.Run, steps []model.StepSpec) error {
	if _, err := tx.Exec(ctx, `UPDATE runs SET steps = $2 WHERE id = $1`, r.ID, steps); err != nil {
		return fmt.Errorf("advance: refresh steps of run %d: %w", r.ID, err)
	}
	r.Steps = steps
	return nil
}

// newAttempt sets attempt + 1 (a late T4b then does nothing) and clears the
// end-state and call marks. A non-nil createdAt moves the run to the back of
// the line, as a restarted run does (R18).
func newAttempt(ctx context.Context, tx pgx.Tx, r *model.Run, createdAt *time.Time) error {
	if createdAt == nil {
		createdAt = &r.CreatedAt
	}
	if _, err := tx.Exec(ctx, `UPDATE runs SET attempt = attempt + 1, expired_by = '', call_started_at = NULL,
		created_at = $2 WHERE id = $1`, r.ID, *createdAt); err != nil {
		return fmt.Errorf("advance: new attempt for run %d: %w", r.ID, err)
	}
	r.Attempt++
	r.ExpiredBy, r.CallStartedAt, r.CreatedAt = "", nil, *createdAt
	return nil
}

// enqueueNext enqueues the step after cur, or marks the run Done.
func enqueueNext(ctx context.Context, tx pgx.Tx, clk clock.Clock, r *model.Run, cur model.Step) error {
	next, ok, err := nextFor(ctx, tx, r, cur, nil)
	if err != nil {
		return err
	}
	if !ok {
		return markDone(ctx, tx, r)
	}
	return enterOrStop(ctx, tx, clk, r, next)
}

func markDone(ctx context.Context, tx pgx.Tx, r *model.Run) error {
	if _, err := tx.Exec(ctx, `UPDATE runs SET state = 'Done' WHERE id = $1`, r.ID); err != nil {
		return fmt.Errorf("advance: run %d done: %w", r.ID, err)
	}
	r.State = model.StateDone
	return nil
}

func windowOpen(ctx context.Context, tx pgx.Tx, contactID int64, now time.Time) (bool, error) {
	var until *time.Time
	if err := tx.QueryRow(ctx, `SELECT window_until FROM contacts WHERE id = $1`, contactID).Scan(&until); err != nil {
		return false, fmt.Errorf("advance: contact %d: %w", contactID, err)
	}
	return until != nil && until.After(now), nil
}
