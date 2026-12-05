package engine_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/store"
	"github.com/million-chat/mc/internal/store/storetest"
)

var t0 = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

type fixture struct {
	pool *pgxpool.Pool
	clk  *clock.Fake
	run  model.Run
}

// newFixture inserts an account, buckets, workflow, contact and a run.
func newFixture(t *testing.T, status string, window *time.Time, steps string) *fixture {
	t.Helper()
	ctx := context.Background()
	pool := storetest.MigratedDB(t)
	x := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	var acct, wf, contact, runID int64
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(pool.QueryRow(ctx, `WITH u AS (INSERT INTO users (email) VALUES ('a@x.test') RETURNING id),
		ws AS (INSERT INTO workspaces (owner_id) SELECT id FROM u RETURNING id)
		INSERT INTO ig_accounts (workspace_id, ig_user_id) SELECT id, 'acct' FROM ws RETURNING id`).Scan(&acct))
	for _, b := range []struct {
		k    model.LimitKind
		rate float64
	}{{model.LimitSendAPI, 360000}, {model.LimitPrivateReply, 200}, {model.LimitCommentReply, 80}, {model.LimitProfileRead, 200}} {
		x(`INSERT INTO rate_buckets (ig_account_id, limit_kind, rate, ceiling, next_slot) VALUES ($1,$2,$3,$3,$4)`, acct, b.k, b.rate, t0)
	}
	must(pool.QueryRow(ctx, `INSERT INTO workflows (ig_account_id, media_id, live_steps, status) VALUES ($1,'m',$2,$3) RETURNING id`,
		acct, steps, status).Scan(&wf))
	must(pool.QueryRow(ctx, `INSERT INTO contacts (ig_account_id, ig_user_id, window_until) VALUES ($1,'u',$2) RETURNING id`,
		acct, window).Scan(&contact))
	created := t0.Add(-time.Hour)
	must(pool.QueryRow(ctx, `INSERT INTO runs (workflow_id, steps, ig_account_id, contact_id, origin, state, step, limit_kind, created_at, due_at)
		VALUES ($1,$2,$3,$4,'comment','Held','greeting','private_reply',$5,$5) RETURNING id`,
		wf, steps, acct, contact, created).Scan(&runID))
	f := &fixture{pool: pool, clk: clock.NewFake(t0)}
	f.run = model.Run{ID: runID, WorkflowID: wf, IGAccountID: acct, ContactID: contact, Attempt: 1, CreatedAt: created}
	must(json.Unmarshal([]byte(steps), &f.run.Steps))
	return f
}

func (f *fixture) enqueue(t *testing.T, step model.Step) {
	t.Helper()
	err := store.InTx(context.Background(), f.pool, func(tx pgx.Tx) error {
		return engine.Enqueue(context.Background(), tx, f.clk, &f.run, step)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// stored reads the run row back, to prove Enqueue saved it.
func (f *fixture) stored(t *testing.T) (step, state, kind string, due, created time.Time) {
	t.Helper()
	err := f.pool.QueryRow(context.Background(), `SELECT step, state, limit_kind, due_at, created_at FROM runs WHERE id=$1`, f.run.ID).
		Scan(&step, &state, &kind, &due, &created)
	if err != nil {
		t.Fatal(err)
	}
	return
}

const defaultSteps = `[{"kind":"greeting"},{"kind":"follow_gate"},{"kind":"link"}]`
const replySteps = `[{"kind":"public_reply"},{"kind":"greeting"}]`

func TestEnqueue_PausedGoesHeld(t *testing.T) {
	f := newFixture(t, "paused", nil, defaultSteps)
	f.enqueue(t, model.StepGreeting)
	_, state, _, due, _ := f.stored(t)
	if state != "Held" || !due.Equal(t0) {
		t.Fatalf("state=%s due=%v, want Held at %v", state, due, t0)
	}
}

func TestEnqueue_ActiveGoesQueued(t *testing.T) {
	f := newFixture(t, "active", nil, defaultSteps)
	f.enqueue(t, model.StepGreeting)
	if _, state, _, _, _ := f.stored(t); state != "Queued" {
		t.Fatalf("state=%s, want Queued", state)
	}
}

func TestEnqueue_GreetingRowFollowsWindow(t *testing.T) {
	open := t0.Add(time.Hour)
	closed := t0.Add(-time.Hour)
	for _, c := range []struct {
		name   string
		window *time.Time
		want   string
	}{{"open", &open, "send_api"}, {"closed", &closed, "private_reply"}, {"none", nil, "private_reply"}} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, "active", c.window, defaultSteps)
			f.enqueue(t, model.StepGreeting)
			step, _, kind, _, _ := f.stored(t)
			if kind != c.want || step != "greeting" || string(f.run.LimitKind) != c.want {
				t.Fatalf("step=%s kind=%s run=%s, want %s", step, kind, f.run.LimitKind, c.want)
			}
		})
	}
}

func TestEnqueue_KeepsCreatedAt(t *testing.T) {
	f := newFixture(t, "active", nil, defaultSteps)
	f.enqueue(t, model.StepGreeting)
	if _, _, _, _, created := f.stored(t); !created.Equal(t0.Add(-time.Hour)) {
		t.Fatalf("created_at = %v", created)
	}
}

func setSlot(t *testing.T, f *fixture, kind model.LimitKind, slot time.Time) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `UPDATE rate_buckets SET next_slot=$3 WHERE ig_account_id=$1 AND limit_kind=$2`,
		f.run.IGAccountID, kind, slot); err != nil {
		t.Fatal(err)
	}
}

func TestEnqueue_FollowCheckSlotInTime(t *testing.T) {
	w := t0.Add(23 * time.Hour)
	f := newFixture(t, "active", &w, defaultSteps)
	setSlot(t, f, model.LimitProfileRead, t0.Add(4*time.Second))
	f.enqueue(t, model.StepFollowCheck)
	if step, state, kind, _, _ := f.stored(t); step != "follow_check" || state != "Queued" || kind != "profile_read" {
		t.Fatalf("got %s %s %s", step, state, kind)
	}
}

// Review item 1: a busy profile_read bucket must not count as "not
// following". With the window open, the check waits for its slot.
func TestEnqueue_FollowCheckWaitsForSlotWhileWindowOpen(t *testing.T) {
	w := t0.Add(23 * time.Hour)
	f := newFixture(t, "active", &w, defaultSteps)
	setSlot(t, f, model.LimitProfileRead, t0.Add(17*time.Second))
	f.enqueue(t, model.StepFollowCheck)
	if step, state, kind, _, _ := f.stored(t); step != "follow_check" || state != "Queued" || kind != "profile_read" {
		t.Fatalf("got %s %s %s, want follow_check Queued profile_read", step, state, kind)
	}
}

// Only a check that cannot run before the window closes falls to the
// not-following rule.
func TestEnqueue_FollowCheckNoSlotBeforeWindowEndGoesToFollowAsk(t *testing.T) {
	w := t0.Add(5 * time.Second)
	f := newFixture(t, "active", &w, defaultSteps)
	setSlot(t, f, model.LimitProfileRead, t0.Add(10*time.Second))
	f.enqueue(t, model.StepFollowCheck)
	step, state, kind, _, _ := f.stored(t)
	if step != "follow_ask" || state != "Queued" || kind != "send_api" {
		t.Fatalf("got %s %s %s", step, state, kind)
	}
	var n int
	f.pool.QueryRow(context.Background(), `SELECT count(*) FROM run_steps WHERE run_id=$1`, f.run.ID).Scan(&n)
	if n != 0 {
		t.Fatalf("follow check no-slot wrote %d ledger rows", n)
	}
}

func TestEnqueue_FollowCheckQueueAheadCounts(t *testing.T) {
	// profile_read rate 200/h = 18 s per slot: one run ahead pushes past a
	// window that closes in 10 s.
	w := t0.Add(10 * time.Second)
	f := newFixture(t, "active", &w, defaultSteps)
	if _, err := f.pool.Exec(context.Background(), `INSERT INTO contacts (ig_account_id, ig_user_id) VALUES ($1,'v')`, f.run.IGAccountID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(context.Background(), `INSERT INTO runs (workflow_id, steps, ig_account_id, contact_id, origin, state, step, limit_kind, created_at, due_at)
		SELECT workflow_id, steps, ig_account_id, (SELECT id FROM contacts WHERE ig_user_id='v'), 'comment','Queued','follow_check','profile_read',$2,$2
		FROM runs WHERE id=$1`, f.run.ID, t0); err != nil {
		t.Fatal(err)
	}
	f.enqueue(t, model.StepFollowCheck)
	if step, _, _, _, _ := f.stored(t); step != "follow_ask" {
		t.Fatalf("step = %s, want follow_ask", step)
	}
}

// A queued reply older than PublicReplyQueueMax is dropped as skipped; one
// whose job never finished is recorded uncertain and not sent again.
func TestSweepQueuedReplies(t *testing.T) {
	for _, c := range []struct {
		name       string
		queued     time.Time
		dispatched *time.Time
		want       string
	}{
		{"too old", t0.Add(-25 * time.Hour), nil, "skipped"},
		{"stuck job", t0.Add(-time.Hour), ptr(t0.Add(-10 * time.Minute)), "uncertain"},
		{"waiting", t0.Add(-time.Hour), nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, "active", nil, replySteps)
			if _, err := f.pool.Exec(context.Background(), `INSERT INTO public_reply_queue (run_id, ig_account_id, attempt, queued_at, dispatched_at)
				VALUES ($1, $2, 1, $3, $4)`, f.run.ID, f.run.IGAccountID, c.queued, c.dispatched); err != nil {
				t.Fatal(err)
			}
			if err := engine.SweepQueuedReplies(context.Background(), f.pool, f.clk, t0.Add(-2*time.Minute)); err != nil {
				t.Fatal(err)
			}
			if st, _ := f.ledgerRow(t, model.StepPublicReply, 1); st != c.want {
				t.Fatalf("ledger = %q, want %q", st, c.want)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

// Review item 2: a public reply with no slot in time waits in the side queue
// and the run moves on; nothing is written to the ledger yet.
func TestEnqueue_PublicReplyNoSlotQueuesAndMovesOn(t *testing.T) {
	f := newFixture(t, "active", nil, replySteps)
	f.run.Step = model.StepPublicReply
	setSlot(t, f, model.LimitCommentReply, t0.Add(2*time.Minute))
	f.enqueue(t, model.StepPublicReply)
	step, state, kind, _, _ := f.stored(t)
	if step != "greeting" || state != "Queued" || kind != "private_reply" {
		t.Fatalf("got %s %s %s", step, state, kind)
	}
	var queued, ledger int
	f.pool.QueryRow(context.Background(), `SELECT count(*) FROM public_reply_queue WHERE run_id=$1 AND attempt=1 AND dispatched_at IS NULL`, f.run.ID).Scan(&queued)
	f.pool.QueryRow(context.Background(), `SELECT count(*) FROM run_steps WHERE run_id=$1 AND step='public_reply'`, f.run.ID).Scan(&ledger)
	if queued != 1 || ledger != 0 {
		t.Fatalf("queued=%d ledger rows=%d, want 1 and 0", queued, ledger)
	}
}

func TestEnqueue_PublicReplyNoSlotLastStepIsDone(t *testing.T) {
	f := newFixture(t, "active", nil, `[{"kind":"public_reply"}]`)
	setSlot(t, f, model.LimitCommentReply, t0.Add(2*time.Minute))
	f.enqueue(t, model.StepPublicReply)
	if _, state, _, _, _ := f.stored(t); state != "Done" {
		t.Fatalf("state = %s, want Done", state)
	}
}

func TestEnqueue_PublicReplySlotInTime(t *testing.T) {
	f := newFixture(t, "active", nil, replySteps)
	setSlot(t, f, model.LimitCommentReply, t0.Add(30*time.Second))
	f.enqueue(t, model.StepPublicReply)
	if step, state, _, _, _ := f.stored(t); step != "public_reply" || state != "Queued" {
		t.Fatalf("got %s %s", step, state)
	}
}
