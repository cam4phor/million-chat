// Package scenario is the test harness for the design §8.9 scenarios: a real
// Postgres database, River inserts, a fake clock and a fake Meta.
package scenario

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"

	"github.com/million-chat/mc/internal/actions"
	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/dispatch"
	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/ingest"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/router"
	"github.com/million-chat/mc/internal/store"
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

	Handler     http.Handler // T1, the webhook handler
	AppSecret   []byte
	VerifyToken string

	reels    int // media id counter
	comments int // comment id counter
	mids     int // message id counter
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
	clk := clock.NewFake(Start)
	cfg := ingest.Config{AppSecret: []byte("test-app-secret"), VerifyToken: "test-verify-token"}
	return &World{
		T:           t,
		Ctx:         t.Context(),
		Pool:        pool,
		Clock:       clk,
		Meta:        metafake.New(),
		River:       riv,
		Handler:     ingest.NewHandler(cfg, pool, clk, riv),
		AppSecret:   cfg.AppSecret,
		VerifyToken: cfg.VerifyToken,
	}
}

// Sign returns the X-Hub-Signature-256 header value for body.
func (w *World) Sign(body string) string {
	return ingest.Sign(w.AppSecret, []byte(body))
}

// post signs body and POSTs it to the webhook handler; it must answer 200.
func (w *World) post(body string) {
	w.T.Helper()
	req := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader(body))
	req.Header.Set("X-Hub-Signature-256", w.Sign(body))
	rec := httptest.NewRecorder()
	w.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		w.T.Fatalf("scenario: webhook answered %d: %s", rec.Code, rec.Body.String())
	}
}

func (w *World) igUserID(acct int64) string {
	w.T.Helper()
	var id string
	if err := w.Pool.QueryRow(w.Ctx, `SELECT ig_user_id FROM ig_accounts WHERE id = $1`, acct).Scan(&id); err != nil {
		w.T.Fatalf("scenario: account %d: %v", acct, err)
	}
	return id
}

// workRouteJobs works every available route job (T2) with the router's worker
// and every picker job with the picker worker (the World's clock and fake
// Meta), deleting each job afterwards, until none remain. Jobs are listed and
// deleted through River's client API; production code never touches river_job.
func (w *World) workRouteJobs() {
	w.T.Helper()
	route := router.NewRouteWorker(w.Pool, w.Clock, w.River)
	picker := actions.NewPickerWorker(w.Pool, w.Meta, w.Clock)
	for {
		res, err := w.River.JobList(w.Ctx, river.NewJobListParams().
			Kinds("route", "picker").States(rivertype.JobStateAvailable).First(100))
		if err != nil {
			w.T.Fatalf("scenario: list route jobs: %v", err)
		}
		if len(res.Jobs) == 0 {
			return
		}
		for _, row := range res.Jobs {
			var err error
			switch row.Kind {
			case "route":
				err = work(w.Ctx, route, row)
			case "picker":
				err = work(w.Ctx, picker, row)
			}
			if err != nil {
				w.T.Fatalf("scenario: %s job %d: %v", row.Kind, row.ID, err)
			}
			if _, err := w.River.JobDelete(w.Ctx, row.ID); err != nil {
				w.T.Fatalf("scenario: delete %s job %d: %v", row.Kind, row.ID, err)
			}
		}
	}
}

// work decodes row's args and calls the worker directly.
func work[T river.JobArgs](ctx context.Context, worker river.Worker[T], row *rivertype.JobRow) error {
	var args T
	if err := json.Unmarshal(row.EncodedArgs, &args); err != nil {
		return fmt.Errorf("args: %w", err)
	}
	return worker.Work(ctx, &river.Job[T]{JobRow: row, Args: args})
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// messaging posts one messaging item for the account.
func (w *World) messaging(acct int64, item map[string]any) {
	w.T.Helper()
	w.post(mustJSON(map[string]any{
		"object": "instagram",
		"entry": []any{map[string]any{
			"id": w.igUserID(acct), "time": w.Clock.Now().Unix(),
			"messaging": []any{item},
		}},
	}))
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
	if err := store.InTx(w.Ctx, w.Pool, func(tx pgx.Tx) error { return store.CreateBuckets(w.Ctx, tx, id, now) }); err != nil {
		w.T.Fatalf("scenario: Account(%q): buckets: %v", name, err)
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

// ContinueSteps is DefaultSteps with a follow gate that sends the link even
// when the person still does not follow.
func ContinueSteps() []model.StepSpec {
	s := DefaultSteps()
	s[1].Config = json.RawMessage(`{"if_not_following":"continue"}`)
	return s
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
// It tells the fake Meta who wrote the comment and returns a new comment id.
func (w *World) Comment(acct int64, mediaID, user, text string) (commentID string) {
	w.T.Helper()
	w.comments++
	commentID = fmt.Sprintf("comment_%d", w.comments)
	w.Meta.Commenter(commentID, user)
	w.post(mustJSON(map[string]any{
		"object": "instagram",
		"entry": []any{map[string]any{
			"id": w.igUserID(acct), "time": w.Clock.Now().Unix(),
			"changes": []any{map[string]any{
				"field": "comments",
				"value": map[string]any{
					"id": commentID, "text": text,
					"from":  map[string]any{"id": user, "username": user},
					"media": map[string]any{"id": mediaID},
				},
			}},
		}},
	}))
	w.workRouteJobs()
	return commentID
}

// Tap sends a signed postback webhook (a button tap) through T1.
func (w *World) Tap(acct int64, user, payload string) {
	w.T.Helper()
	w.mids++
	w.messaging(acct, map[string]any{
		"sender": map[string]any{"id": user}, "recipient": map[string]any{"id": w.igUserID(acct)},
		"timestamp": w.Clock.Now().UnixMilli(),
		"postback":  map[string]any{"mid": fmt.Sprintf("mid_%d", w.mids), "payload": payload, "title": "tap"},
	})
	w.workRouteJobs()
}

// DM sends a signed message webhook through T1.
func (w *World) DM(acct int64, user, text string) {
	w.T.Helper()
	w.mids++
	w.messaging(acct, map[string]any{
		"sender": map[string]any{"id": user}, "recipient": map[string]any{"id": w.igUserID(acct)},
		"timestamp": w.Clock.Now().UnixMilli(),
		"message":   map[string]any{"mid": fmt.Sprintf("mid_%d", w.mids), "text": text},
	})
	w.workRouteJobs()
}

// Echo sends the webhook Meta delivers for a message the account itself sent
// to user (is_echo): sender is the account, recipient the user.
func (w *World) Echo(acct int64, user, text string) {
	w.T.Helper()
	w.mids++
	w.messaging(acct, map[string]any{
		"sender": map[string]any{"id": w.igUserID(acct)}, "recipient": map[string]any{"id": user},
		"timestamp": w.Clock.Now().UnixMilli(),
		"message":   map[string]any{"mid": fmt.Sprintf("mid_%d", w.mids), "text": text, "is_echo": true},
	})
	w.workRouteJobs()
}

// SetLastSubscribedOK sets acct's last_subscribed_ok (nil clears it).
func (w *World) SetLastSubscribedOK(acct int64, at *time.Time) {
	w.T.Helper()
	w.exec(`UPDATE ig_accounts SET last_subscribed_ok = $2 WHERE id = $1`, acct, at)
}

// LastSubscribedOK returns acct's last_subscribed_ok.
func (w *World) LastSubscribedOK(acct int64) *time.Time {
	w.T.Helper()
	var at *time.Time
	if err := w.Pool.QueryRow(w.Ctx, `SELECT last_subscribed_ok FROM ig_accounts WHERE id = $1`, acct).Scan(&at); err != nil {
		w.T.Fatalf("scenario: LastSubscribedOK(%d): %v", acct, err)
	}
	return at
}

// CheckSubscriptions runs the hourly subscription check (dispatch.CheckSubscriptions
// under its advisory lock), then works the route jobs it queued. It returns
// the check's error.
func (w *World) CheckSubscriptions() error {
	w.T.Helper()
	err := dispatch.CheckSubscriptions(w.Ctx, w.Pool, w.Clock, w.Meta, w.River)
	w.workRouteJobs()
	return err
}

// StepWorkers is the step-worker count the World's dispatcher shares out
// (design §3.2 default).
const StepWorkers = 200

// Tick runs one dispatcher tick (dispatch.Tick under the dispatcher's
// advisory lock), works every released step job, then route jobs.
func (w *World) Tick() {
	w.T.Helper()
	w.workRouteJobs()
	if err := dispatch.Dispatch(w.Ctx, w.Pool, w.Clock, w.River, StepWorkers); err != nil {
		w.T.Fatalf("scenario: dispatcher tick: %v", err)
	}
	w.workStepJobs()
	w.workRouteJobs()
}

// stepKinds are the River kinds of the six step jobs.
var stepKinds = []string{"public_reply", "greeting", "delivery_check", "follow_check", "follow_ask", "link", "public_reply_later"}

// workStepJobs works every available step job with the generic step worker
// (fake clock, fake Meta), deleting each afterwards, until none remain.
func (w *World) workStepJobs() {
	w.T.Helper()
	acts := engine.Actions(func(s model.Step) engine.Action { return actions.New(w.Meta).ForStep(s) })
	for {
		res, err := w.River.JobList(w.Ctx, river.NewJobListParams().
			Kinds(stepKinds...).States(rivertype.JobStateAvailable).First(100))
		if err != nil {
			w.T.Fatalf("scenario: list step jobs: %v", err)
		}
		if len(res.Jobs) == 0 {
			return
		}
		for _, row := range res.Jobs {
			if err := workStep(w, acts, row); err != nil {
				w.T.Fatalf("scenario: %s job %d: %v", row.Kind, row.ID, err)
			}
			if _, err := w.River.JobDelete(w.Ctx, row.ID); err != nil {
				w.T.Fatalf("scenario: delete %s job %d: %v", row.Kind, row.ID, err)
			}
		}
	}
}

func workStep(w *World, acts engine.Actions, row *rivertype.JobRow) error {
	if row.Kind == (engine.PublicReplyLaterArgs{}).Kind() {
		return work(w.Ctx, engine.NewPublicReplyLaterWorker(w.Pool, w.Clock, acts), row)
	}
	switch model.Step(row.Kind) {
	case model.StepPublicReply:
		return work(w.Ctx, engine.NewStepWorker[engine.PublicReplyArgs](w.Pool, w.Clock, acts), row)
	case model.StepGreeting:
		return work(w.Ctx, engine.NewStepWorker[engine.GreetingArgs](w.Pool, w.Clock, acts), row)
	case model.StepDeliveryCheck:
		return work(w.Ctx, engine.NewStepWorker[engine.DeliveryCheckArgs](w.Pool, w.Clock, acts), row)
	case model.StepFollowCheck:
		return work(w.Ctx, engine.NewStepWorker[engine.FollowCheckArgs](w.Pool, w.Clock, acts), row)
	case model.StepFollowAsk:
		return work(w.Ctx, engine.NewStepWorker[engine.FollowAskArgs](w.Pool, w.Clock, acts), row)
	case model.StepLink:
		return work(w.Ctx, engine.NewStepWorker[engine.LinkArgs](w.Pool, w.Clock, acts), row)
	}
	return fmt.Errorf("unknown step kind %q", row.Kind)
}

// RunFor advances the clock in 1 s steps, calling Tick each step and the
// sweeper every 60 s.
func (w *World) RunFor(d time.Duration) {
	w.T.Helper()
	for i := 1; i <= int(d/time.Second); i++ {
		w.Tick()
		w.Clock.Advance(time.Second)
		if i%60 == 0 {
			w.sweep()
		}
	}
}

// sweep runs the sweeper (dispatch.Sweep, design §8.5) once.
func (w *World) sweep() {
	w.T.Helper()
	if err := dispatch.Sweep(w.Ctx, w.Pool, w.Clock); err != nil {
		w.T.Fatalf("scenario: sweep: %v", err)
	}
}

// StartStep runs T4a for the run's current step now (the run must be
// Queued); finish() makes the Meta call and runs T4b. For "during the call"
// scenarios.
func (w *World) StartStep(runID int64) (finish func()) {
	w.T.Helper()
	var args engine.StepArgs
	if err := w.Pool.QueryRow(w.Ctx, `UPDATE runs SET state = 'Dispatched' WHERE id = $1 AND state = 'Queued'
		RETURNING id, attempt`, runID).Scan(&args.RunID, &args.Attempt); err != nil {
		w.T.Fatalf("scenario: StartStep(%d): run not Queued: %v", runID, err)
	}
	c, err := engine.Begin(w.Ctx, w.Pool, w.Clock, args)
	if err != nil || c == nil {
		w.T.Fatalf("scenario: StartStep(%d): T4a: call=%v err=%v", runID, c, err)
	}
	return func() {
		w.T.Helper()
		o := actions.New(w.Meta).ForStep(c.Run.Step).Run(w.Ctx, c.Run, c.Config)
		if err := engine.Finish(w.Ctx, w.Pool, w.Clock, c, o); err != nil {
			w.T.Fatalf("scenario: StartStep(%d): T4b: %v", runID, err)
		}
	}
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

// Outcome returns comments.outcome for commentID ("" while unrouted).
func (w *World) Outcome(commentID string) string {
	w.T.Helper()
	var o *string
	if err := w.Pool.QueryRow(w.Ctx, `SELECT outcome FROM comments WHERE comment_id = $1`, commentID).Scan(&o); err != nil {
		w.T.Fatalf("scenario: Outcome(%q): %v", commentID, err)
	}
	if o == nil {
		return ""
	}
	return *o
}

// RunCount returns the number of runs in the database.
func (w *World) RunCount() int {
	w.T.Helper()
	var n int
	if err := w.Pool.QueryRow(w.Ctx, `SELECT count(*) FROM runs`).Scan(&n); err != nil {
		w.T.Fatalf("scenario: RunCount: %v", err)
	}
	return n
}

// RunEvent is one run_events row: a throttle, account pause, retry or check
// on a step attempt.
type RunEvent struct {
	Step          model.Step
	Attempt       int
	Kind          string
	Code, Subcode int
	At            time.Time
}

// Events returns the run's run_events rows in insert order.
func (w *World) Events(runID int64) []RunEvent {
	w.T.Helper()
	rows, err := w.Pool.Query(w.Ctx, `SELECT step, attempt, kind, code, subcode, at
		FROM run_events WHERE run_id = $1 ORDER BY id`, runID)
	if err != nil {
		w.T.Fatalf("scenario: Events(%d): %v", runID, err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (RunEvent, error) {
		var e RunEvent
		err := row.Scan(&e.Step, &e.Attempt, &e.Kind, &e.Code, &e.Subcode, &e.At)
		return e, err
	})
	if err != nil {
		w.T.Fatalf("scenario: Events(%d): %v", runID, err)
	}
	return out
}

// RoutedAt returns message_dedup.routed_at for mid (nil while unrouted).
func (w *World) RoutedAt(mid string) *time.Time {
	w.T.Helper()
	var at *time.Time
	if err := w.Pool.QueryRow(w.Ctx, `SELECT routed_at FROM message_dedup WHERE mid = $1`, mid).Scan(&at); err != nil {
		w.T.Fatalf("scenario: RoutedAt(%q): %v", mid, err)
	}
	return at
}
