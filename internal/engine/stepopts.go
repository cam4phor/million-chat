package engine

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/million-chat/mc/internal/clock"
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
	// follow. After each "Done" tap it checks again. 0 means 1.
	MaxAsks int `json:"max_asks"`
	// IfNotFollowing is what a follow gate does when the person still does
	// not follow after the last ask: "stop" (the default; the run ends and
	// the later steps are not sent) or "continue" (the later steps are sent
	// anyway).
	IfNotFollowing string `json:"if_not_following"`
}

// Follow gate endings.
const (
	IfNotFollowingStop     = "stop"
	IfNotFollowingContinue = "continue"
)

// stopNotFollowing is what nextFor returns when a required follow gate ends
// the run.
const stopNotFollowing model.Step = "!not_following"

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
	if o.IfNotFollowing != IfNotFollowingContinue {
		o.IfNotFollowing = IfNotFollowingStop
	}
	return o
}

// nextFor is NextStep plus the follow gate's settings. A person who does not
// follow is asked, and checked again after each Done tap, until they were
// asked MaxAsks times. Then a "stop" gate ends the run (stopNotFollowing) and
// a "continue" gate moves past itself. After the last ask a "continue" gate
// does not check again.
func nextFor(ctx context.Context, tx pgx.Tx, r *model.Run, cur model.Step, followed *bool) (model.Step, bool, error) {
	notFollowing := cur == model.StepFollowCheck && (followed == nil || !*followed)
	if !notFollowing && cur != model.StepFollowAsk {
		next, ok := NextStep(r.Steps, cur, followed)
		return next, ok, nil
	}
	o := OptionsFor(r.Steps, model.StepFollowAsk)
	asks, err := followAsks(ctx, tx, r)
	if err != nil {
		return "", false, err
	}
	if notFollowing {
		if asks < o.MaxAsks {
			return model.StepFollowAsk, true, nil
		}
		if o.IfNotFollowing == IfNotFollowingStop {
			return stopNotFollowing, true, nil
		}
	} else if o.IfNotFollowing == IfNotFollowingStop || asks < o.MaxAsks {
		return model.StepFollowCheck, true, nil // after a Done tap: check again
	}
	next, ok := nextAfter(r.Steps, model.StepFollowAsk)
	return next, ok, nil
}

// enterOrStop enqueues next, or ends the run when a follow gate stops it.
func enterOrStop(ctx context.Context, tx pgx.Tx, clk clock.Clock, r *model.Run, next model.Step) error {
	if next == stopNotFollowing {
		return expire(ctx, tx, r, "not_following")
	}
	return Enqueue(ctx, tx, clk, r, next)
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
