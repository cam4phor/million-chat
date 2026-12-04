package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/store"
)

var (
	// ErrNotReplayable: only a Failed run, or one Expired by its deadline,
	// can be replayed, and never at a step that was sent (§4.1 item 9).
	ErrNotReplayable = errors.New("only a failed or expired run can be replayed, and never a message already sent")
	// ErrCallInProgress: the run is in a Meta call (§4.1 item 8).
	ErrCallInProgress = errors.New("a message is being sent right now, try again in a minute")
	// ErrNoRun: no such run.
	ErrNoRun = errors.New("engine: no such run")
)

// Replay re-runs a Failed run, or one Expired by its deadline, as a new
// attempt through the same checks (design §4.1 item 9, §8.1 T4a). A Failed
// run goes back to the first step whose latest run_steps row is failed or
// uncertain; an Expired run to its current step. The public reply is
// best-effort and never stops a run, so it is not replayed. A step whose
// latest row is sent is never sent again: ErrNotReplayable.
//
// The run is locked FOR UPDATE, then the workflow read FOR SHARE (as Advance
// and T4a do, R37); a workflow no longer live (unpublished or draft) is
// ErrNotReplayable. The run keeps its own steps copy (R60), takes attempt + 1
// and goes to the back of the line (R18), and Enqueue places it (Held if the
// workflow is paused).
func Replay(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock, runID int64) error {
	return store.InTx(ctx, pool, func(tx pgx.Tx) error {
		r, err := LockRun(ctx, tx, `id = $1`, runID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoRun
		}
		if err != nil {
			return fmt.Errorf("replay: run %d: %w", runID, err)
		}
		var status string
		if err := tx.QueryRow(ctx, `SELECT status FROM workflows WHERE id = $1 FOR SHARE`, r.WorkflowID).Scan(&status); err != nil {
			return fmt.Errorf("replay: workflow %d: %w", r.WorkflowID, err)
		}
		latest, err := latestRows(ctx, tx, r.ID)
		if err != nil {
			return err
		}
		step, err := replayTarget(r, status, latest)
		if err != nil {
			return err
		}
		now := clk.Now()
		if err := newAttempt(ctx, tx, r, &now); err != nil {
			return err
		}
		return Enqueue(ctx, tx, clk, r, step)
	})
}

// replayTarget is the one place that decides whether a run may be replayed
// and at which step: ErrNotReplayable unless it is Failed or Expired by its
// deadline, its workflow is live, and the step to retry was not sent.
func replayTarget(r *model.Run, workflowStatus string, latest map[model.Step]string) (model.Step, error) {
	if r.State != model.StateFailed && !(r.State == model.StateExpired && r.ExpiredBy == "deadline") {
		return "", ErrNotReplayable
	}
	if workflowStatus != "active" && workflowStatus != "paused" {
		return "", ErrNotReplayable
	}
	step := replayStep(r, latest)
	if latest[step] == "sent" {
		return "", ErrNotReplayable
	}
	return step, nil
}

// CanReplay reports whether Replay would accept the run now (a read without
// locks, for showing the Replay button); false for an unknown run.
func CanReplay(ctx context.Context, pool *pgxpool.Pool, runID int64) (bool, error) {
	r := model.Run{ID: runID}
	var status string
	err := pool.QueryRow(ctx, `SELECT r.state, r.expired_by, r.step, r.steps, w.status FROM runs r JOIN workflows w ON w.id = r.workflow_id
		WHERE r.id = $1`, runID).Scan(&r.State, &r.ExpiredBy, &r.Step, &r.Steps, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("can replay: run %d: %w", runID, err)
	}
	latest, err := latestRows(ctx, pool, runID)
	if err != nil {
		return false, err
	}
	_, err = replayTarget(&r, status, latest)
	return err == nil, nil
}

// replayStep is the step a replay starts at: for a Failed run the first step
// of the run's own steps whose latest row is failed or uncertain (the public
// reply aside), else the run's step; the delivery check replays its greeting.
func replayStep(r *model.Run, latest map[model.Step]string) model.Step {
	if r.State == model.StateFailed {
		for _, s := range r.Steps {
			for _, step := range expand(s.Kind) {
				if step == model.StepPublicReply {
					continue
				}
				if st := latest[step]; st == "failed" || st == "uncertain" {
					return step
				}
			}
		}
	}
	if r.Step == model.StepDeliveryCheck {
		return model.StepGreeting
	}
	return r.Step
}

// expand lists the steps a spec kind runs as.
func expand(kind string) []model.Step {
	if kind == "follow_gate" {
		return []model.Step{model.StepFollowCheck, model.StepFollowAsk}
	}
	return []model.Step{model.Step(kind)}
}

// latestRows maps each step of the run to the state of its latest run_steps
// row (highest attempt).
func latestRows(ctx context.Context, tx interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, runID int64) (map[model.Step]string, error) {
	rows, err := tx.Query(ctx, `SELECT DISTINCT ON (step) step, state FROM run_steps
		WHERE run_id = $1 ORDER BY step, attempt DESC`, runID)
	if err != nil {
		return nil, fmt.Errorf("replay: ledger of run %d: %w", runID, err)
	}
	out := map[model.Step]string{}
	var step model.Step
	var state string
	if _, err := pgx.ForEachRow(rows, []any{&step, &state}, func() error {
		out[step] = state
		return nil
	}); err != nil {
		return nil, fmt.Errorf("replay: ledger of run %d: %w", runID, err)
	}
	return out, nil
}

// ResetContact is "reset test commenter" (design §4.1 item 8): it deletes
// the contact's run on the workflow, with its run_steps and run_events
// (ON DELETE CASCADE), unless the run is Calling (ErrCallInProgress). The
// contact and its comments, with their outcomes, stay. A run on a workflow
// outside workspace ws, or no run, is ErrNoRun. A step job already queued for
// the run finds it gone and does nothing.
func ResetContact(ctx context.Context, pool *pgxpool.Pool, ws, workflowID, contactID int64) error {
	return store.InTx(ctx, pool, func(tx pgx.Tx) error {
		r, err := LockRun(ctx, tx, `workflow_id = $1 AND contact_id = $2
			AND ig_account_id IN (SELECT id FROM ig_accounts WHERE workspace_id = $3)`, workflowID, contactID, ws)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoRun
		}
		if err != nil {
			return fmt.Errorf("reset: run of contact %d on workflow %d: %w", contactID, workflowID, err)
		}
		if r.State == model.StateCalling {
			return ErrCallInProgress
		}
		if _, err := tx.Exec(ctx, `DELETE FROM runs WHERE id = $1`, r.ID); err != nil {
			return fmt.Errorf("reset: delete run %d: %w", r.ID, err)
		}
		return nil
	})
}
