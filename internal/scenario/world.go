// Package scenario is the test harness for the design §8.9 scenarios: a real
// Postgres database, River inserts, a fake clock and a fake Meta.
package scenario

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/store/storetest"
)

// Start is the fake clock's first reading in every World.
var Start = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

// World is one scenario's universe. Its fields are for tests that need to
// reach past the helpers (set a bucket's next_slot, script Meta, read rows).
type World struct {
	T     *testing.T
	Ctx   context.Context
	Pool  *pgxpool.Pool
	Clock *clock.Fake
	Meta  *metafake.Fake
	River *river.Client[pgx.Tx] // insert-only: no queues, no workers

	reels int // media id counter
}

// ReelOpts configures one workflow. Empty Keywords means any comment matches
// (design §4.1 item 3). Steps defaults to greeting, follow_gate, link.
type ReelOpts struct {
	Keywords  []string
	DMKeyword string
	Steps     []model.StepSpec
	Paused    bool
}

// New gives the test a fresh database copied from the migrated template.
func New(t *testing.T) *World {
	t.Helper()
	pool := storetest.MigratedDB(t)
	riv, err := river.NewClient(riverpgxv5.New(pool), &river.Config{})
	if err != nil {
		t.Fatalf("scenario: river client: %v", err)
	}
	return &World{
		T:     t,
		Ctx:   t.Context(),
		Pool:  pool,
		Clock: clock.NewFake(Start),
		Meta:  metafake.New(),
		River: riv,
	}
}

func (w *World) exec(sql string, args ...any) {
	w.T.Helper()
	if _, err := w.Pool.Exec(w.Ctx, sql, args...); err != nil {
		w.T.Fatalf("scenario: %s: %v", sql, err)
	}
}

// Account connects an Instagram account with ig_user_id = name and creates
// its rate buckets (design §8.6) with next_slot = now. Rates are per hour.
func (w *World) Account(name string) int64 {
	w.T.Helper()
	now := w.Clock.Now()
	var id int64
	err := w.Pool.QueryRow(w.Ctx, `
		WITH u AS (INSERT INTO users (email) VALUES ($1) RETURNING id),
		     ws AS (INSERT INTO workspaces (owner_id) SELECT id FROM u RETURNING id)
		INSERT INTO ig_accounts (workspace_id, ig_user_id, status, last_subscribed_ok)
		SELECT id, $2, 'active', $3 FROM ws RETURNING id`,
		name+"@example.test", name, now).Scan(&id)
	if err != nil {
		w.T.Fatalf("scenario: Account(%q): %v", name, err)
	}
	buckets := []struct {
		kind          model.LimitKind
		rate, ceiling float64
	}{
		{model.LimitPrivateReply, engine.PrivateReplyStartPerHour, engine.PrivateReplyCeilingHour},
		{model.LimitSendAPI, engine.SendAPIPerSecond * 3600, engine.SendAPIPerSecond * 3600},
		{model.LimitCommentReply, engine.CommentReplyPerHour, engine.CommentReplyPerHour},
		{model.LimitProfileRead, engine.ProfileReadPerHour, engine.ProfileReadPerHour},
		{model.LimitConvRead, engine.ConvReadPerSecond * 3600, engine.ConvReadPerSecond * 3600},
		{model.LimitAll, 0, 0}, // account-wide pause row only
	}
	for _, b := range buckets {
		w.exec(`INSERT INTO rate_buckets (ig_account_id, limit_kind, rate, ceiling, next_slot)
			VALUES ($1, $2, $3, $4, $5)`, id, b.kind, b.rate, b.ceiling, now)
	}
	return id
}

// DefaultSteps is the workflow used when ReelOpts.Steps is empty.
func DefaultSteps() []model.StepSpec {
	return []model.StepSpec{
		{Kind: "greeting", Config: json.RawMessage(`{}`)},
		{Kind: "follow_gate", Config: json.RawMessage(`{}`)},
		{Kind: "link", Config: json.RawMessage(`{}`)},
	}
}

// Reel publishes a workflow on a new reel of acct.
func (w *World) Reel(acct int64, o ReelOpts) (workflowID int64, mediaID string) {
	w.T.Helper()
	steps := o.Steps
	if len(steps) == 0 {
		steps = DefaultSteps()
	}
	for i := range steps {
		if steps[i].Config == nil {
			steps[i].Config = json.RawMessage(`{}`)
		}
	}
	keywords := o.Keywords
	if keywords == nil {
		keywords = []string{}
	}
	status := "active"
	if o.Paused {
		status = "paused"
	}
	w.reels++
	mediaID = fmt.Sprintf("media_%d_%d", acct, w.reels)
	err := w.Pool.QueryRow(w.Ctx, `
		INSERT INTO workflows (ig_account_id, media_id, draft_steps, live_steps, keywords, dm_keyword, status, published_at)
		VALUES ($1, $2, $3, $3, $4, $5, $6, $7) RETURNING id`,
		acct, mediaID, steps, keywords, o.DMKeyword, status, w.Clock.Now()).Scan(&workflowID)
	if err != nil {
		w.T.Fatalf("scenario: Reel: %v", err)
	}
	return workflowID, mediaID
}

// Comment sends a signed comment webhook through T1, then works route jobs.
func (w *World) Comment(acct int64, mediaID, user, text string) (commentID string) {
	w.T.Helper()
	w.T.Fatalf("not wired: Task 5")
	return ""
}

// Tap sends a signed postback webhook (a button tap) through T1.
func (w *World) Tap(acct int64, user, payload string) {
	w.T.Helper()
	w.T.Fatalf("not wired: Task 5")
}

// DM sends a signed message webhook through T1.
func (w *World) DM(acct int64, user, text string) {
	w.T.Helper()
	w.T.Fatalf("not wired: Task 5")
}

// Tick runs a dispatcher tick, then works every released step job, then
// route jobs. Until Task 10 wires it, it is a no-op on an idle World and
// fails the test if there is anything to do.
func (w *World) Tick() {
	w.T.Helper()
	var queued int
	if err := w.Pool.QueryRow(w.Ctx, `SELECT count(*) FROM runs WHERE state IN ('Queued', 'Dispatched')`).Scan(&queued); err != nil {
		w.T.Fatalf("scenario: Tick: %v", err)
	}
	jobs, err := w.River.JobList(w.Ctx, river.NewJobListParams().First(1))
	if err != nil {
		w.T.Fatalf("scenario: Tick: list jobs: %v", err)
	}
	if queued > 0 || len(jobs.Jobs) > 0 {
		w.T.Fatalf("not wired: Task 10")
	}
}

// RunFor advances the clock in 1 s steps, calling Tick each step and the
// sweeper every 60 s.
func (w *World) RunFor(d time.Duration) {
	w.T.Helper()
	w.T.Fatalf("not wired: Task 10")
}

// StartStep runs T4a for the run's current step now; finish() makes the Meta
// call and runs T4b. For "during the call" scenarios.
func (w *World) StartStep(runID int64) (finish func()) {
	w.T.Helper()
	w.T.Fatalf("not wired: Task 9")
	return func() {}
}

const runColumns = `r.id, r.workflow_id, r.comment_id, r.steps, r.ig_account_id, r.contact_id, r.origin,
	r.state, r.step, r.attempt, r.greeting_resent, r.limit_kind, r.created_at, r.due_at,
	r.call_started_at, r.button_sent_at, r.expired_by`

// RunOf returns the run of user on workflowID; the test fails if there is none.
func (w *World) RunOf(workflowID int64, user string) model.Run {
	w.T.Helper()
	var r model.Run
	err := w.Pool.QueryRow(w.Ctx, `SELECT `+runColumns+`
		FROM runs r JOIN contacts c ON c.id = r.contact_id
		WHERE r.workflow_id = $1 AND c.ig_user_id = $2`, workflowID, user).Scan(
		&r.ID, &r.WorkflowID, &r.CommentID, &r.Steps, &r.IGAccountID, &r.ContactID, &r.Origin,
		&r.State, &r.Step, &r.Attempt, &r.GreetingResent, &r.LimitKind, &r.CreatedAt, &r.DueAt,
		&r.CallStartedAt, &r.ButtonSentAt, &r.ExpiredBy)
	if err != nil {
		w.T.Fatalf("scenario: RunOf(%d, %q): %v", workflowID, user, err)
	}
	return r
}

// Ledger returns the run's run_steps rows ordered by attempt, then step.
func (w *World) Ledger(runID int64) []model.RunStep {
	w.T.Helper()
	rows, err := w.Pool.Query(w.Ctx, `SELECT run_id, step, attempt, state, meta_error_code, meta_error_subcode, done_at
		FROM run_steps WHERE run_id = $1 ORDER BY attempt, step`, runID)
	if err != nil {
		w.T.Fatalf("scenario: Ledger(%d): %v", runID, err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.RunStep, error) {
		var s model.RunStep
		err := row.Scan(&s.RunID, &s.Step, &s.Attempt, &s.State, &s.Code, &s.Subcode, &s.DoneAt)
		return s, err
	})
	if err != nil {
		w.T.Fatalf("scenario: Ledger(%d): %v", runID, err)
	}
	return out
}

// Payload is the button payload for a step of a run: "r:<run_id>:<step>".
func (w *World) Payload(runID int64, step model.Step) string {
	return fmt.Sprintf("r:%d:%s", runID, step)
}
