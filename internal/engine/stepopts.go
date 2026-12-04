package engine

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/million-chat/mc/internal/model"
)

// StepOptions are settings a step's config may carry next to its kind's own
// fields.
type StepOptions struct {
	// Retries is how many times a send whose result is unknown (Meta code 1
	// or 2, HTTP 5xx, a timeout) is sent again before the run gives up. The
	// person may then get the message twice. 0, the default, keeps the
	// design's rule: no retry where Meta does not refuse duplicates.
	Retries int `json:"retries"`
	// MaxAsks is how many times a follow gate asks a person who does not
	// follow. After each "Done" tap but the last, it checks again. 0 means 1.
	MaxAsks int `json:"max_asks"`
}

// Limits of the step options.
const (
	MaxStepRetries = 5
	MaxFollowAsks  = 5
)

// OptionsFor reads the options of the spec that expands to step. A delivery
// check belongs to the greeting.
func OptionsFor(specs []model.StepSpec, step model.Step) StepOptions {
	if step == model.StepDeliveryCheck {
		step = model.StepGreeting
	}
	var o StepOptions
	for _, s := range specs {
		if expandsTo(s.Kind, step) {
			_ = json.Unmarshal(s.Config, &o)
			break
		}
	}
	o.Retries = max(0, min(o.Retries, MaxStepRetries))
	o.MaxAsks = max(1, min(o.MaxAsks, MaxFollowAsks))
	return o
}

// nextFor is NextStep plus the follow gate's ask count: a person who does not
// follow is asked again, after a fresh check, until they were asked MaxAsks
// times; then the run moves past the gate (the link is sent anyway).
func nextFor(ctx context.Context, tx pgx.Tx, r *model.Run, cur model.Step, followed *bool) (model.Step, bool, error) {
	notFollowing := cur == model.StepFollowCheck && (followed == nil || !*followed)
	if !notFollowing && cur != model.StepFollowAsk {
		next, ok := NextStep(r.Steps, cur, followed)
		return next, ok, nil
	}
	asks, err := followAsks(ctx, tx, r)
	if err != nil {
		return "", false, err
	}
	if asks < OptionsFor(r.Steps, model.StepFollowAsk).MaxAsks {
		if notFollowing {
			return model.StepFollowAsk, true, nil
		}
		return model.StepFollowCheck, true, nil // after a Done tap: check again
	}
	next, ok := nextAfter(r.Steps, model.StepFollowAsk)
	return next, ok, nil
}

// followAsks counts the follow asks sent in this pass of the run: those after
// its latest greeting, so a restarted run starts its count again.
func followAsks(ctx context.Context, tx pgx.Tx, r *model.Run) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `SELECT count(DISTINCT attempt) FROM run_steps
		WHERE run_id = $1 AND step = 'follow_ask' AND state = 'sent'
		AND attempt > COALESCE((SELECT max(attempt) FROM run_steps WHERE run_id = $1 AND step = 'greeting'), 0)`,
		r.ID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("engine: follow asks of run %d: %w", r.ID, err)
	}
	return n, nil
}
