package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/store"
)

// StepArgs is what every step job carries (design §7 river_job: run_id and
// attempt). The attempt check in T4a stops a duplicate job from acting.
type StepArgs struct {
	RunID   int64 `json:"run_id"`
	Attempt int   `json:"attempt"`
}

func (a StepArgs) stepArgs() StepArgs { return a }

// StepJob is one of the six step job args types (R3): River kind and queue
// are the step name, and a job runs once (design §8.4 Outcomes).
type StepJob interface {
	river.JobArgs
	stepArgs() StepArgs
}

type (
	PublicReplyArgs   struct{ StepArgs }
	GreetingArgs      struct{ StepArgs }
	DeliveryCheckArgs struct{ StepArgs }
	FollowCheckArgs   struct{ StepArgs }
	FollowAskArgs     struct{ StepArgs }
	LinkArgs          struct{ StepArgs }
)

func (PublicReplyArgs) Kind() string   { return string(model.StepPublicReply) }
func (GreetingArgs) Kind() string      { return string(model.StepGreeting) }
func (DeliveryCheckArgs) Kind() string { return string(model.StepDeliveryCheck) }
func (FollowCheckArgs) Kind() string   { return string(model.StepFollowCheck) }
func (FollowAskArgs) Kind() string     { return string(model.StepFollowAsk) }
func (LinkArgs) Kind() string          { return string(model.StepLink) }

func (a PublicReplyArgs) InsertOpts() river.InsertOpts   { return stepOpts(a.Kind()) }
func (a GreetingArgs) InsertOpts() river.InsertOpts      { return stepOpts(a.Kind()) }
func (a DeliveryCheckArgs) InsertOpts() river.InsertOpts { return stepOpts(a.Kind()) }
func (a FollowCheckArgs) InsertOpts() river.InsertOpts   { return stepOpts(a.Kind()) }
func (a FollowAskArgs) InsertOpts() river.InsertOpts     { return stepOpts(a.Kind()) }
func (a LinkArgs) InsertOpts() river.InsertOpts          { return stepOpts(a.Kind()) }

func stepOpts(kind string) river.InsertOpts { return river.InsertOpts{Queue: kind, MaxAttempts: 1} }

// ArgsFor returns the job args for a run's step, for the dispatcher to insert.
func ArgsFor(step model.Step, a StepArgs) StepJob {
	switch step {
	case model.StepPublicReply:
		return PublicReplyArgs{a}
	case model.StepGreeting:
		return GreetingArgs{a}
	case model.StepDeliveryCheck:
		return DeliveryCheckArgs{a}
	case model.StepFollowCheck:
		return FollowCheckArgs{a}
	case model.StepFollowAsk:
		return FollowAskArgs{a}
	}
	return LinkArgs{a}
}

// Action is the part of a step's action (design §8.3) the step job calls.
// actions.Action satisfies it; engine cannot import actions (actions imports
// engine for the step table).
type Action interface {
	Run(ctx context.Context, r *model.Run, cfg json.RawMessage) model.Outcome
}

// Actions returns the action for a step.
type Actions func(model.Step) Action

// Call is a run that passed T4a: its row (state Calling, with the loaded
// ContactIGUserID and CommentedAt) and the config of its step.
type Call struct {
	Run    *model.Run
	Config json.RawMessage
}

// StepWorker is the one generic step worker: T4a, the action with a 30 s
// deadline, then T4b.
type StepWorker[T StepJob] struct {
	river.WorkerDefaults[T]
	pool    *pgxpool.Pool
	clk     clock.Clock
	actions Actions
	obs     StepObserver
}

// StepObserver sees each outcome that T4b applied (a late result that was
// ignored is not reported). It is a small interface so engine does not import
// the metrics package.
type StepObserver interface {
	StepOutcome(step, outcome string)
}

// StepOption configures the step workers.
type StepOption func(*workerOpts)

type workerOpts struct{ obs StepObserver }

// WithObserver reports applied outcomes to obs.
func WithObserver(obs StepObserver) StepOption { return func(o *workerOpts) { o.obs = obs } }

func NewStepWorker[T StepJob](pool *pgxpool.Pool, clk clock.Clock, actions Actions, opts ...StepOption) *StepWorker[T] {
	var o workerOpts
	for _, f := range opts {
		f(&o)
	}
	return &StepWorker[T]{pool: pool, clk: clk, actions: actions, obs: o.obs}
}

func (w *StepWorker[T]) Work(ctx context.Context, job *river.Job[T]) error {
	c, err := Begin(ctx, w.pool, w.clk, job.Args.stepArgs())
	if err != nil || c == nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, MetaCallDeadline)
	o := w.actions(c.Run.Step).Run(callCtx, c.Run, c.Config)
	cancel()
	// R45: the call has happened; a job context cancelled now (shutdown)
	// must not lose its result, so T4b gets its own bounded context.
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), FinishTimeout)
	defer cancel()
	applied, err := finish(finishCtx, w.pool, w.clk, c, o)
	if applied && w.obs != nil {
		w.obs.StepOutcome(string(c.Run.Step), o.Kind)
	}
	return err
}

// AddStepWorkers registers the step worker for every step kind.
func AddStepWorkers(workers *river.Workers, pool *pgxpool.Pool, clk clock.Clock, actions Actions, opts ...StepOption) {
	river.AddWorker(workers, NewStepWorker[PublicReplyArgs](pool, clk, actions, opts...))
	river.AddWorker(workers, NewStepWorker[GreetingArgs](pool, clk, actions, opts...))
	river.AddWorker(workers, NewStepWorker[DeliveryCheckArgs](pool, clk, actions, opts...))
	river.AddWorker(workers, NewStepWorker[FollowCheckArgs](pool, clk, actions, opts...))
	river.AddWorker(workers, NewStepWorker[FollowAskArgs](pool, clk, actions, opts...))
	river.AddWorker(workers, NewStepWorker[LinkArgs](pool, clk, actions, opts...))
	river.AddWorker(workers, NewPublicReplyLaterWorker(pool, clk, actions))
}

// Begin is T4a (design §8.1). With the run locked it proceeds only if the run
// is Dispatched at the job's attempt, the contact exists, the step's deadline
// is ahead, the workflow is active and no pause covers the bucket or the
// account. Then the run goes Calling and Begin returns the Call. If a check
// fails, Begin applies its effect and returns nil: contact gone → Expired;
// deadline passed → the step's rule; workflow paused → enqueue (Held);
// unpublished → Expired; paused bucket → Queued, place kept.
func Begin(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock, args StepArgs) (*Call, error) {
	var call *Call
	err := store.InTx(ctx, pool, func(tx pgx.Tx) error {
		call = nil
		now := clk.Now()
		r, err := LockRun(ctx, tx, `id = $1`, args.RunID)
		if errors.Is(err, pgx.ErrNoRows) {
			slog.Info("step: run gone", "run_id", args.RunID)
			return nil
		}
		if err != nil {
			return err
		}
		if r.State != model.StateDispatched || r.Attempt != args.Attempt {
			slog.Info("step: run moved on", "run_id", r.ID, "comment_id", commentID(r), "state", r.State, "attempt", r.Attempt, "job_attempt", args.Attempt)
			return nil
		}

		contact, ok, err := LoadTargets(ctx, tx, r)
		if err != nil {
			return err
		}
		if !ok {
			return expire(ctx, tx, r, "")
		}
		var commentedAt time.Time
		if r.CommentedAt != nil {
			commentedAt = *r.CommentedAt
		}
		if !Deadline(r.Step, *r, contact, commentedAt).After(now) {
			return ApplyDeadlineRule(ctx, tx, clk, r)
		}

		var status string
		if err := tx.QueryRow(ctx, `SELECT status FROM workflows WHERE id = $1 FOR SHARE`, r.WorkflowID).Scan(&status); err != nil {
			return fmt.Errorf("step: workflow %d: %w", r.WorkflowID, err)
		}
		switch status {
		case "unpublished":
			return expire(ctx, tx, r, "unpublish")
		case "paused":
			return Enqueue(ctx, tx, clk, r, r.Step)
		}

		var paused bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM rate_buckets WHERE ig_account_id = $1
			AND limit_kind IN ($2, 'all') AND paused_until > $3)`, r.IGAccountID, r.LimitKind, now).Scan(&paused); err != nil {
			return fmt.Errorf("step: pause check: %w", err)
		}
		if paused {
			return setState(ctx, tx, r, model.StateQueued)
		}

		if r.Step == model.StepDeliveryCheck {
			if r.GreetingSentFrom, err = greetingSentFrom(ctx, tx, r.ID); err != nil {
				return err
			}
		}
		r.CallStartedAt = &now
		if _, err := tx.Exec(ctx, `UPDATE runs SET state = 'Calling', call_started_at = $2 WHERE id = $1`,
			r.ID, r.CallStartedAt); err != nil {
			return fmt.Errorf("step: run %d calling: %w", r.ID, err)
		}
		r.State = model.StateCalling
		call = &Call{Run: r, Config: configFor(r.Steps, r.Step)}
		return nil
	})
	return call, err
}

// Finish is T4b (design §8.1): only if the run is still Calling at the call's
// attempt, write the ledger and apply the outcome. Otherwise a tap or the
// sweeper has already moved the run, and nothing changes.
func Finish(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock, c *Call, o model.Outcome) error {
	_, err := finish(ctx, pool, clk, c, o)
	return err
}

// finish is Finish; applied is false when the result was late and ignored.
func finish(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock, c *Call, o model.Outcome) (applied bool, err error) {
	err = store.InTx(ctx, pool, func(tx pgx.Tx) error {
		applied = false
		r, err := LockRun(ctx, tx, `id = $1 AND state = 'Calling' AND attempt = $2 AND step = $3`,
			c.Run.ID, c.Run.Attempt, c.Run.Step)
		if errors.Is(err, pgx.ErrNoRows) {
			slog.Info("step: late result ignored", "run_id", c.Run.ID, "comment_id", commentID(c.Run), "attempt", c.Run.Attempt, "outcome", o.Kind)
			return nil
		}
		if err != nil {
			return err
		}
		r.ContactIGUserID, r.CommentedAt, r.GreetingSentFrom = c.Run.ContactIGUserID, c.Run.CommentedAt, c.Run.GreetingSentFrom
		if err := Apply(ctx, tx, clk, r, o); err != nil {
			return err
		}
		applied = true
		return expireIfUnpublished(ctx, tx, r)
	})
	return applied && err == nil, err
}

// expireIfUnpublished ends a run that Apply left alive when its workflow was
// unpublished during the call (R36): the call's row is already written.
func expireIfUnpublished(ctx context.Context, tx pgx.Tx, r *model.Run) error {
	switch r.State {
	case model.StateDone, model.StateFailed, model.StateExpired:
		return nil
	}
	var status string
	if err := tx.QueryRow(ctx, `SELECT status FROM workflows WHERE id = $1 FOR SHARE`, r.WorkflowID).Scan(&status); err != nil {
		return fmt.Errorf("step: workflow %d: %w", r.WorkflowID, err)
	}
	if status != "unpublished" {
		return nil
	}
	return expire(ctx, tx, r, "unpublish")
}

// LoadTargets fills r's ContactIGUserID and CommentedAt (R23) and returns the
// contact; false if the contact no longer exists.
func LoadTargets(ctx context.Context, tx pgx.Tx, r *model.Run) (model.Contact, bool, error) {
	c := model.Contact{ID: r.ContactID, IGAccountID: r.IGAccountID}
	err := tx.QueryRow(ctx, `SELECT ig_user_id, window_until FROM contacts WHERE id = $1`, r.ContactID).
		Scan(&c.IGUserID, &c.WindowUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, false, nil
	}
	if err != nil {
		return c, false, fmt.Errorf("step: contact %d: %w", r.ContactID, err)
	}
	r.ContactIGUserID = c.IGUserID
	if r.CommentedAt, err = commentedAt(ctx, tx, r); err != nil {
		return c, false, err
	}
	return c, true, nil
}

// commentedAt returns the commented_at of r's comment; nil without one.
func commentedAt(ctx context.Context, tx pgx.Tx, r *model.Run) (*time.Time, error) {
	if r.CommentID == nil {
		return nil, nil
	}
	var at time.Time
	err := tx.QueryRow(ctx, `SELECT commented_at FROM comments WHERE comment_id = $1`, *r.CommentID).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("step: comment %s: %w", *r.CommentID, err)
	}
	return &at, nil
}

// greetingSentFrom is the done_at of the run's latest uncertain greeting row
// minus the Meta call deadline (R27): the call started no earlier. nil
// without such a row.
func greetingSentFrom(ctx context.Context, tx pgx.Tx, runID int64) (*time.Time, error) {
	var done *time.Time
	if err := tx.QueryRow(ctx, `SELECT max(done_at) FROM run_steps
		WHERE run_id = $1 AND step = 'greeting' AND state = 'uncertain'`, runID).Scan(&done); err != nil {
		return nil, fmt.Errorf("step: greeting row of run %d: %w", runID, err)
	}
	if done == nil {
		return nil, nil
	}
	from := done.Add(-MetaCallDeadline)
	return &from, nil
}

// configFor returns the config of the spec a step comes from: the greeting's
// for the delivery check, follow_gate's for the follow check and ask.
func configFor(specs []model.StepSpec, step model.Step) json.RawMessage {
	kind := string(step)
	switch step {
	case model.StepDeliveryCheck:
		kind = string(model.StepGreeting)
	case model.StepFollowCheck, model.StepFollowAsk:
		kind = "follow_gate"
	}
	for _, s := range specs {
		if s.Kind == kind {
			return s.Config
		}
	}
	return nil
}

const runColumns = `id, workflow_id, comment_id, steps, ig_account_id, contact_id, origin, state, step, attempt,
	greeting_resent, limit_kind, created_at, due_at, call_started_at, button_sent_at, expired_by`

// LockRun selects one run FOR UPDATE; where is a condition on runs with
// placeholders filled by args. pgx.ErrNoRows if none matches.
func LockRun(ctx context.Context, tx pgx.Tx, where string, args ...any) (*model.Run, error) {
	var r model.Run
	err := tx.QueryRow(ctx, `SELECT `+runColumns+` FROM runs WHERE `+where+` FOR UPDATE`, args...).Scan(
		&r.ID, &r.WorkflowID, &r.CommentID, &r.Steps, &r.IGAccountID, &r.ContactID, &r.Origin,
		&r.State, &r.Step, &r.Attempt, &r.GreetingResent, &r.LimitKind, &r.CreatedAt, &r.DueAt,
		&r.CallStartedAt, &r.ButtonSentAt, &r.ExpiredBy)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// commentID is the run's comment id for logs; empty for a run without one.
func commentID(r *model.Run) string {
	if r.CommentID == nil {
		return ""
	}
	return *r.CommentID
}
