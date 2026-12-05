package engine_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/store"
)

// callable gives the fixture's run a comment (commented_at = t0), the conv_read
// and `all` bucket rows, and puts it Dispatched on step with limit kind.
func (f *fixture) callable(t *testing.T, step model.Step, kind model.LimitKind) {
	t.Helper()
	ctx := context.Background()
	for _, sql := range []string{
		`INSERT INTO comments (comment_id, ig_account_id, media_id, contact_id, commented_at, received_at)
			SELECT 'c1', ig_account_id, 'm', contact_id, $2, $2 FROM runs WHERE id = $1`,
		`UPDATE runs SET comment_id = 'c1', due_at = $2 WHERE id = $1`,
		`INSERT INTO rate_buckets (ig_account_id, limit_kind, rate, ceiling, next_slot)
			SELECT ig_account_id, k, 0, 0, $2 FROM runs, unnest(ARRAY['conv_read', 'all']) k WHERE id = $1`,
	} {
		if _, err := f.pool.Exec(ctx, sql, f.run.ID, t0); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	f.runAt(t, model.StateDispatched, step, kind, "")
}

func (f *fixture) begin(t *testing.T) *engine.Call {
	t.Helper()
	c, err := engine.Begin(context.Background(), f.pool, f.clk, engine.StepArgs{RunID: f.run.ID, Attempt: f.run.Attempt})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (f *fixture) finish(t *testing.T, c *engine.Call, o model.Outcome) {
	t.Helper()
	if err := engine.Finish(context.Background(), f.pool, f.clk, c, o); err != nil {
		t.Fatal(err)
	}
}

// ledgerRow returns state and code of the run_steps row, "" if none.
func (f *fixture) ledgerRow(t *testing.T, step model.Step, attempt int) (string, int) {
	t.Helper()
	var st string
	var code int
	err := f.pool.QueryRow(context.Background(), `SELECT state, meta_error_code FROM run_steps
		WHERE run_id=$1 AND step=$2 AND attempt=$3`, f.run.ID, step, attempt).Scan(&st, &code)
	if err == pgx.ErrNoRows {
		return "", 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return st, code
}

func (f *fixture) pausedUntil(t *testing.T, kind model.LimitKind) (*time.Time, int) {
	t.Helper()
	var until *time.Time
	var level int
	if err := f.pool.QueryRow(context.Background(), `SELECT paused_until, backoff_level FROM rate_buckets
		WHERE ig_account_id=$1 AND limit_kind=$2`, f.run.IGAccountID, kind).Scan(&until, &level); err != nil {
		t.Fatal(err)
	}
	return until, level
}

// Review Focus 2: a tap and a late T4b on the same run; exactly one of them
// records the greeting and moves the run on.
func TestTapVsLateFinish_Race(t *testing.T) {
	w := t0.Add(23 * time.Hour) // the tap opened the window, as the router records it
	f := newFixture(t, "active", &w, defaultSteps)
	f.callable(t, model.StepGreeting, model.LimitPrivateReply)
	for i := range 100 {
		if _, err := f.pool.Exec(context.Background(), `DELETE FROM run_steps WHERE run_id = $1`, f.run.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.pool.Exec(context.Background(), `UPDATE runs SET attempt = 1 WHERE id = $1`, f.run.ID); err != nil {
			t.Fatal(err)
		}
		f.runAt(t, model.StateDispatched, model.StepGreeting, model.LimitPrivateReply, "")
		c := f.begin(t)
		if c == nil {
			t.Fatal("Begin returned nil")
		}
		var wg sync.WaitGroup
		errs := make(chan error, 2)
		wg.Go(func() { // A: the tap, as the router does it
			errs <- store.InTx(context.Background(), f.pool, func(tx pgx.Tx) error {
				r, err := engine.LockRun(context.Background(), tx, `id = $1`, f.run.ID)
				if err != nil {
					return err
				}
				_, err = engine.Advance(context.Background(), tx, f.clk, r, engine.Event{Kind: "tap", Step: model.StepGreeting})
				return err
			})
		})
		wg.Go(func() { // B: the late T4b
			errs <- engine.Finish(context.Background(), f.pool, f.clk, c, model.Outcome{Kind: "Next"})
		})
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("iteration %d: %v", i, err)
			}
		}
		var rows, sent int
		if err := f.pool.QueryRow(context.Background(), `SELECT count(*), count(*) FILTER (WHERE state='sent' AND attempt=1)
			FROM run_steps WHERE run_id=$1 AND step='greeting'`, f.run.ID).Scan(&rows, &sent); err != nil {
			t.Fatal(err)
		}
		got := f.load(t)
		if rows != 1 || sent != 1 || got.Step != model.StepFollowCheck || got.State != model.StateQueued || got.Attempt != 2 {
			t.Fatalf("iteration %d: greeting rows=%d sent=%d run=%+v", i, rows, sent, got)
		}
	}
}

func TestBegin_ProceedsToCalling(t *testing.T) {
	f := newFixture(t, "active", nil, `[{"kind":"greeting","config":{"text":"hi"}},{"kind":"link"}]`)
	f.callable(t, model.StepGreeting, model.LimitPrivateReply)
	c := f.begin(t)
	if c == nil {
		t.Fatal("Begin returned nil")
	}
	got := f.load(t)
	if got.State != model.StateCalling || got.CallStartedAt == nil || !got.CallStartedAt.Equal(t0) {
		t.Fatalf("run = %+v, want Calling since t0", got)
	}
	if c.Run.ContactIGUserID != "u" || c.Run.CommentedAt == nil || !c.Run.CommentedAt.Equal(t0) ||
		string(c.Config) != `{"text": "hi"}` || c.Run.State != model.StateCalling {
		t.Fatalf("call = %+v config %s", c.Run, c.Config)
	}
}

// R27: the delivery check sets its own call_started_at; the conversation is
// read from the uncertain greeting's done_at minus the Meta call deadline.
func TestBegin_DeliveryCheck(t *testing.T) {
	open := t0.Add(time.Hour)
	f := newFixture(t, "active", &open, defaultSteps)
	f.callable(t, model.StepDeliveryCheck, model.LimitConvRead)
	greetingDone := t0.Add(-40 * time.Second)
	if _, err := f.pool.Exec(context.Background(), `INSERT INTO run_steps (run_id, step, attempt, state, done_at)
		VALUES ($1, 'greeting', 1, 'uncertain', $2)`, f.run.ID, greetingDone); err != nil {
		t.Fatal(err)
	}
	c := f.begin(t)
	if c == nil {
		t.Fatal("Begin returned nil")
	}
	if got := f.load(t); got.CallStartedAt == nil || !got.CallStartedAt.Equal(t0) {
		t.Fatalf("call_started_at = %v, want %v", got.CallStartedAt, t0)
	}
	want := greetingDone.Add(-engine.MetaCallDeadline)
	if c.Run.GreetingSentFrom == nil || !c.Run.GreetingSentFrom.Equal(want) {
		t.Fatalf("GreetingSentFrom = %v, want %v", c.Run.GreetingSentFrom, want)
	}
}

func TestBegin_Checks(t *testing.T) {
	t.Run("attempt mismatch does nothing", func(t *testing.T) {
		f := newFixture(t, "active", nil, defaultSteps)
		f.callable(t, model.StepGreeting, model.LimitPrivateReply)
		c, err := engine.Begin(context.Background(), f.pool, f.clk, engine.StepArgs{RunID: f.run.ID, Attempt: 2})
		if err != nil || c != nil {
			t.Fatalf("c=%v err=%v", c, err)
		}
		if got := f.load(t); got.State != model.StateDispatched {
			t.Fatalf("run = %+v", got)
		}
	})
	t.Run("not Dispatched does nothing", func(t *testing.T) {
		f := newFixture(t, "active", nil, defaultSteps)
		f.callable(t, model.StepGreeting, model.LimitPrivateReply)
		f.runAt(t, model.StateQueued, model.StepGreeting, model.LimitPrivateReply, "")
		if c := f.begin(t); c != nil {
			t.Fatal("Begin on a Queued run")
		}
	})
	t.Run("missing run does nothing", func(t *testing.T) {
		f := newFixture(t, "active", nil, defaultSteps)
		c, err := engine.Begin(context.Background(), f.pool, f.clk, engine.StepArgs{RunID: f.run.ID + 99, Attempt: 1})
		if err != nil || c != nil {
			t.Fatalf("c=%v err=%v", c, err)
		}
	})
	t.Run("deadline passed applies the step's rule", func(t *testing.T) {
		f := newFixture(t, "active", nil, defaultSteps)
		f.callable(t, model.StepGreeting, model.LimitPrivateReply)
		f.clk.Advance(engine.GreetingDeadline)
		if c := f.begin(t); c != nil {
			t.Fatal("Begin past the deadline")
		}
		if got := f.load(t); got.State != model.StateExpired || got.ExpiredBy != "deadline" {
			t.Fatalf("run = %+v, want Expired by deadline", got)
		}
	})
	t.Run("workflow paused goes Held", func(t *testing.T) {
		f := newFixture(t, "paused", nil, defaultSteps)
		f.callable(t, model.StepGreeting, model.LimitPrivateReply)
		if c := f.begin(t); c != nil {
			t.Fatal("Begin on a paused workflow")
		}
		if got := f.load(t); got.State != model.StateHeld || got.Step != model.StepGreeting || !got.CreatedAt.Equal(t0.Add(-time.Hour)) {
			t.Fatalf("run = %+v, want Held, place kept", got)
		}
	})
	t.Run("workflow unpublished expires", func(t *testing.T) {
		f := newFixture(t, "unpublished", nil, defaultSteps)
		f.callable(t, model.StepGreeting, model.LimitPrivateReply)
		if c := f.begin(t); c != nil {
			t.Fatal("Begin on an unpublished workflow")
		}
		if got := f.load(t); got.State != model.StateExpired || got.ExpiredBy != "unpublish" {
			t.Fatalf("run = %+v, want Expired by unpublish", got)
		}
	})
	for _, kind := range []model.LimitKind{model.LimitPrivateReply, model.LimitAll} {
		t.Run("paused "+string(kind)+" row goes back to Queued", func(t *testing.T) {
			f := newFixture(t, "active", nil, defaultSteps)
			f.callable(t, model.StepGreeting, model.LimitPrivateReply)
			if _, err := f.pool.Exec(context.Background(), `UPDATE rate_buckets SET paused_until=$3
				WHERE ig_account_id=$1 AND limit_kind=$2`, f.run.IGAccountID, kind, t0.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			if c := f.begin(t); c != nil {
				t.Fatal("Begin under a pause")
			}
			if got := f.load(t); got.State != model.StateQueued || got.Attempt != 1 || !got.CreatedAt.Equal(t0.Add(-time.Hour)) {
				t.Fatalf("run = %+v, want Queued, place kept", got)
			}
		})
	}
}

// R4: a run whose contact is gone (the data-deletion callback) expires
// without a call. Deleting a contact normally removes its runs too, so the
// foreign keys are bypassed to leave the run in place.
func TestBegin_MissingContactExpires(t *testing.T) {
	f := newFixture(t, "active", nil, defaultSteps)
	f.callable(t, model.StepGreeting, model.LimitPrivateReply)
	err := store.InTx(context.Background(), f.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(context.Background(), `SET LOCAL session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(context.Background(), `DELETE FROM contacts WHERE id = $1`, f.run.ContactID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if c := f.begin(t); c != nil {
		t.Fatal("Begin without a contact")
	}
	if got := f.load(t); got.State != model.StateExpired {
		t.Fatalf("run = %+v, want Expired", got)
	}
}

func TestFinish_GuardDoesNothing(t *testing.T) {
	f := newFixture(t, "active", nil, defaultSteps)
	f.callable(t, model.StepGreeting, model.LimitPrivateReply)
	c := f.begin(t)
	if _, err := f.pool.Exec(context.Background(), `UPDATE runs SET attempt = 2 WHERE id = $1`, f.run.ID); err != nil {
		t.Fatal(err)
	}
	f.finish(t, c, model.Outcome{Kind: "Next"})
	if got := f.load(t); got.State != model.StateCalling {
		t.Fatalf("run = %+v, want unchanged", got)
	}
	if st, _ := f.ledgerRow(t, model.StepGreeting, 1); st != "" {
		t.Fatalf("ledger = %q, want none", st)
	}
}

func TestFinish_Outcomes(t *testing.T) {
	open := t0.Add(time.Hour)
	call := func(t *testing.T, window *time.Time, step model.Step, kind model.LimitKind, attempt int) (*fixture, *engine.Call) {
		t.Helper()
		f := newFixture(t, "active", window, defaultSteps)
		f.callable(t, step, kind)
		if attempt > 1 {
			if _, err := f.pool.Exec(context.Background(), `UPDATE runs SET attempt=$2 WHERE id=$1`, f.run.ID, attempt); err != nil {
				t.Fatal(err)
			}
			f.run.Attempt = attempt
		}
		c := f.begin(t)
		if c == nil {
			t.Fatal("Begin returned nil")
		}
		f.clk.Advance(time.Second)
		return f, c
	}
	now := t0.Add(time.Second)

	t.Run("Next on a step that waits for a tap", func(t *testing.T) {
		f, c := call(t, nil, model.StepGreeting, model.LimitPrivateReply, 1)
		f.finish(t, c, model.Outcome{Kind: "Next"})
		got := f.load(t)
		if got.State != model.StateWaiting || got.Step != model.StepGreeting || got.ButtonSentAt == nil || !got.ButtonSentAt.Equal(now) {
			t.Fatalf("run = %+v, want Waiting with button_sent_at", got)
		}
		if st, _ := f.ledgerRow(t, model.StepGreeting, 1); st != "sent" {
			t.Fatalf("ledger = %q", st)
		}
	})
	t.Run("Next on a step that does not wait", func(t *testing.T) {
		f, c := call(t, &open, model.StepGreeting, model.LimitSendAPI, 1)
		f.finish(t, c, model.Outcome{Kind: "Next"})
		if got := f.load(t); got.State != model.StateQueued || got.Step != model.StepFollowCheck || got.Attempt != 1 {
			t.Fatalf("run = %+v, want Queued on follow_check", got)
		}
	})
	t.Run("Next on follow_check uses Followed", func(t *testing.T) {
		yes, no := true, false
		f, c := call(t, &open, model.StepFollowCheck, model.LimitProfileRead, 1)
		f.finish(t, c, model.Outcome{Kind: "Next", Followed: &yes})
		if got := f.load(t); got.Step != model.StepLink {
			t.Fatalf("followed: run = %+v, want link", got)
		}
		f, c = call(t, &open, model.StepFollowCheck, model.LimitProfileRead, 1)
		f.finish(t, c, model.Outcome{Kind: "Next", Followed: &no})
		if got := f.load(t); got.Step != model.StepFollowAsk {
			t.Fatalf("not followed: run = %+v, want follow_ask", got)
		}
	})
	t.Run("Next on the last step is Done", func(t *testing.T) {
		f, c := call(t, &open, model.StepLink, model.LimitSendAPI, 1)
		f.finish(t, c, model.Outcome{Kind: "Next"})
		if got := f.load(t); got.State != model.StateDone {
			t.Fatalf("run = %+v, want Done", got)
		}
		if st, _ := f.ledgerRow(t, model.StepLink, 1); st != "sent" {
			t.Fatalf("ledger = %q", st)
		}
	})
	t.Run("Retry backs off", func(t *testing.T) {
		for _, c := range []struct {
			attempt int
			wait    time.Duration
		}{{1, 30 * time.Second}, {3, 2 * time.Minute}, {6, 10 * time.Minute}} {
			f, cl := call(t, nil, model.StepGreeting, model.LimitPrivateReply, c.attempt)
			f.finish(t, cl, model.Outcome{Kind: "Retry", Code: 1})
			got := f.load(t)
			if got.State != model.StateQueued || got.Attempt != c.attempt+1 || !got.DueAt.Equal(now.Add(c.wait)) ||
				!got.CreatedAt.Equal(t0.Add(-time.Hour)) {
				t.Fatalf("attempt %d: run = %+v, want Queued, attempt+1, due in %v", c.attempt, got, c.wait)
			}
			if st, code := f.ledgerRow(t, model.StepGreeting, c.attempt); st != "failed" || code != 1 {
				t.Fatalf("ledger = %q %d", st, code)
			}
		}
	})
	t.Run("Throttle pauses the bucket with backoff", func(t *testing.T) {
		f, c := call(t, nil, model.StepGreeting, model.LimitPrivateReply, 1)
		if _, err := f.pool.Exec(context.Background(), `UPDATE rate_buckets SET backoff_level=1
			WHERE ig_account_id=$1 AND limit_kind='private_reply'`, f.run.IGAccountID); err != nil {
			t.Fatal(err)
		}
		f.finish(t, c, model.Outcome{Kind: "Throttle", Code: 4})
		until, level := f.pausedUntil(t, model.LimitPrivateReply)
		if until == nil || !until.Equal(now.Add(180*time.Second)) || level != 2 {
			t.Fatalf("paused_until=%v level=%d, want +180 s, 2", until, level)
		}
		if got := f.load(t); got.State != model.StateQueued || got.Attempt != 1 || !got.CreatedAt.Equal(t0.Add(-time.Hour)) {
			t.Fatalf("run = %+v, want Queued, place kept", got)
		}
		if st, code := f.ledgerRow(t, model.StepGreeting, 1); st != "failed" || code != 4 {
			t.Fatalf("ledger = %q %d", st, code)
		}
	})
	t.Run("Throttle backoff is capped", func(t *testing.T) {
		f, c := call(t, nil, model.StepGreeting, model.LimitPrivateReply, 1)
		if _, err := f.pool.Exec(context.Background(), `UPDATE rate_buckets SET backoff_level=5
			WHERE ig_account_id=$1 AND limit_kind='private_reply'`, f.run.IGAccountID); err != nil {
			t.Fatal(err)
		}
		f.finish(t, c, model.Outcome{Kind: "Throttle", Code: 613})
		if until, _ := f.pausedUntil(t, model.LimitPrivateReply); until == nil || !until.Equal(now.Add(engine.ThrottleBackoffMax)) {
			t.Fatalf("paused_until=%v, want +600 s", until)
		}
	})
	t.Run("code 368 pauses the account 24 h", func(t *testing.T) {
		f, c := call(t, nil, model.StepGreeting, model.LimitPrivateReply, 1)
		f.finish(t, c, model.Outcome{Kind: "PauseAccount", Code: 368})
		if until, _ := f.pausedUntil(t, model.LimitAll); until == nil || !until.Equal(now.Add(24*time.Hour)) {
			t.Fatalf("all paused_until=%v", until)
		}
		if got := f.load(t); got.State != model.StateQueued {
			t.Fatalf("run = %+v, want Queued", got)
		}
	})
	// R11: code 190 both pauses the account and fails the run.
	t.Run("code 190 pauses the account and fails the run", func(t *testing.T) {
		f, c := call(t, nil, model.StepGreeting, model.LimitPrivateReply, 1)
		f.finish(t, c, model.Outcome{Kind: "PauseAccount", Code: 190})
		if until, _ := f.pausedUntil(t, model.LimitAll); until == nil || until.Before(now.AddDate(10, 0, 0)) {
			t.Fatalf("all paused_until=%v, want until reconnect", until)
		}
		if got := f.load(t); got.State != model.StateFailed {
			t.Fatalf("run = %+v, want Failed", got)
		}
		if st, code := f.ledgerRow(t, model.StepGreeting, 1); st != "failed" || code != 190 {
			t.Fatalf("ledger = %q %d", st, code)
		}
	})
	t.Run("Check goes to the delivery check in 30 s", func(t *testing.T) {
		f, c := call(t, &open, model.StepGreeting, model.LimitSendAPI, 1)
		f.finish(t, c, model.Outcome{Kind: "Check", Code: 1})
		got := f.load(t)
		if got.State != model.StateQueued || got.Step != model.StepDeliveryCheck || got.LimitKind != model.LimitConvRead ||
			got.Attempt != 1 || !got.DueAt.Equal(now.Add(engine.DeliveryCheckWait)) {
			t.Fatalf("run = %+v, want delivery_check due in 30 s", got)
		}
		if st, _ := f.ledgerRow(t, model.StepGreeting, 1); st != "uncertain" {
			t.Fatalf("ledger = %q", st)
		}
	})
	t.Run("ResendGreeting enqueues the greeting once more", func(t *testing.T) {
		f, c := call(t, &open, model.StepDeliveryCheck, model.LimitConvRead, 1)
		f.finish(t, c, model.Outcome{Kind: "ResendGreeting"})
		got := f.load(t)
		if got.State != model.StateQueued || got.Step != model.StepGreeting || got.Attempt != 2 || !got.GreetingResent {
			t.Fatalf("run = %+v, want greeting Queued, attempt 2, resent", got)
		}
	})
	t.Run("delivery check Next records the greeting sent", func(t *testing.T) {
		f, c := call(t, &open, model.StepDeliveryCheck, model.LimitConvRead, 1)
		f.addLedger(t, model.StepGreeting, 1, "uncertain")
		f.finish(t, c, model.Outcome{Kind: "Next"})
		if st, _ := f.ledgerRow(t, model.StepGreeting, 1); st != "sent" {
			t.Fatalf("greeting ledger = %q, want sent", st)
		}
		if got := f.load(t); got.Step != model.StepFollowCheck || got.State != model.StateQueued {
			t.Fatalf("run = %+v, want follow_check", got)
		}
	})
	t.Run("Uncertain fails the run", func(t *testing.T) {
		f, c := call(t, &open, model.StepLink, model.LimitSendAPI, 1)
		f.finish(t, c, model.Outcome{Kind: "Uncertain"})
		if got := f.load(t); got.State != model.StateFailed {
			t.Fatalf("run = %+v", got)
		}
		if st, _ := f.ledgerRow(t, model.StepLink, 1); st != "uncertain" {
			t.Fatalf("ledger = %q", st)
		}
	})
	t.Run("Fail records the code", func(t *testing.T) {
		f, c := call(t, &open, model.StepLink, model.LimitSendAPI, 1)
		f.finish(t, c, model.Outcome{Kind: "Fail", Code: 551})
		if got := f.load(t); got.State != model.StateFailed {
			t.Fatalf("run = %+v", got)
		}
		if st, code := f.ledgerRow(t, model.StepLink, 1); st != "failed" || code != 551 {
			t.Fatalf("ledger = %q %d", st, code)
		}
	})
	t.Run("Skip moves on", func(t *testing.T) {
		f, c := call(t, &open, model.StepFollowAsk, model.LimitSendAPI, 1)
		f.finish(t, c, model.Outcome{Kind: "Skip"})
		if got := f.load(t); got.Step != model.StepLink || got.State != model.StateQueued {
			t.Fatalf("run = %+v", got)
		}
		if st, _ := f.ledgerRow(t, model.StepFollowAsk, 1); st != "skipped" {
			t.Fatalf("ledger = %q", st)
		}
	})
	// R44: the public reply is best-effort; a failed or uncertain call is
	// recorded and the run goes on to the next step.
	for _, c := range []struct{ kind, ledger string }{{"Uncertain", "uncertain"}, {"Fail", "failed"}} {
		t.Run("public reply "+c.kind+" moves on", func(t *testing.T) {
			f := newFixture(t, "active", nil, replySteps)
			f.callable(t, model.StepPublicReply, model.LimitCommentReply)
			cl := f.begin(t)
			f.finish(t, cl, model.Outcome{Kind: c.kind, Code: 10})
			if got := f.load(t); got.State != model.StateQueued || got.Step != model.StepGreeting || got.Attempt != 1 {
				t.Fatalf("run = %+v, want Queued on greeting", got)
			}
			if st, code := f.ledgerRow(t, model.StepPublicReply, 1); st != c.ledger || code != 10 {
				t.Fatalf("ledger = %q %d, want %s 10", st, code, c.ledger)
			}
		})
	}
	t.Run("Done ends the run", func(t *testing.T) {
		f, c := call(t, &open, model.StepGreeting, model.LimitSendAPI, 1)
		f.finish(t, c, model.Outcome{Kind: "Done"})
		if got := f.load(t); got.State != model.StateDone {
			t.Fatalf("run = %+v", got)
		}
	})
}

func TestApplyDeadlineRule(t *testing.T) {
	open := t0.Add(time.Hour)
	closed := t0.Add(-time.Minute)
	apply := func(t *testing.T, f *fixture) model.Run {
		t.Helper()
		r := f.load(t)
		if err := store.InTx(context.Background(), f.pool, func(tx pgx.Tx) error {
			return engine.ApplyDeadlineRule(context.Background(), tx, f.clk, &r)
		}); err != nil {
			t.Fatal(err)
		}
		return f.load(t)
	}
	for _, c := range []struct {
		name   string
		window *time.Time
		state  model.State
		step   model.Step
		kind   model.LimitKind
		check  func(t *testing.T, f *fixture, got model.Run)
	}{
		{"greeting window closed expires", nil, model.StateQueued, model.StepGreeting, model.LimitPrivateReply,
			func(t *testing.T, _ *fixture, got model.Run) {
				if got.State != model.StateExpired || got.ExpiredBy != "deadline" {
					t.Fatalf("run = %+v", got)
				}
			}},
		{"DM greeting goes back to the private-reply line", &closed, model.StateQueued, model.StepGreeting, model.LimitSendAPI,
			func(t *testing.T, _ *fixture, got model.Run) {
				if got.State != model.StateQueued || got.LimitKind != model.LimitPrivateReply || !got.CreatedAt.Equal(t0.Add(-time.Hour)) {
					t.Fatalf("run = %+v", got)
				}
			}},
		{"delivery check fails uncertain", &closed, model.StateQueued, model.StepDeliveryCheck, model.LimitConvRead,
			func(t *testing.T, f *fixture, got model.Run) {
				if got.State != model.StateFailed {
					t.Fatalf("run = %+v", got)
				}
				if st, _ := f.ledgerRow(t, model.StepDeliveryCheck, 1); st != "uncertain" {
					t.Fatalf("ledger = %q", st)
				}
			}},
		{"public reply queued", &open, model.StateQueued, model.StepPublicReply, model.LimitCommentReply,
			func(t *testing.T, f *fixture, got model.Run) {
				var n int
				f.pool.QueryRow(context.Background(), `SELECT count(*) FROM public_reply_queue WHERE run_id = $1`, f.run.ID).Scan(&n)
				if n != 1 || got.Step == model.StepPublicReply {
					t.Fatalf("queued = %d, run = %+v; want the reply queued and the run moved on", n, got)
				}
			}},
		{"follow check replaced by follow ask", &open, model.StateQueued, model.StepFollowCheck, model.LimitProfileRead,
			func(t *testing.T, _ *fixture, got model.Run) {
				if got.Step != model.StepFollowAsk || got.State != model.StateQueued {
					t.Fatalf("run = %+v", got)
				}
			}},
		{"link expires", &closed, model.StateQueued, model.StepLink, model.LimitSendAPI,
			func(t *testing.T, _ *fixture, got model.Run) {
				if got.State != model.StateExpired || got.ExpiredBy != "deadline" {
					t.Fatalf("run = %+v", got)
				}
			}},
		{"waiting expires", &open, model.StateWaiting, model.StepFollowAsk, model.LimitSendAPI,
			func(t *testing.T, _ *fixture, got model.Run) {
				if got.State != model.StateExpired {
					t.Fatalf("run = %+v", got)
				}
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			steps := defaultSteps
			if c.step == model.StepPublicReply {
				steps = replySteps
			}
			f := newFixture(t, "active", c.window, steps)
			f.callable(t, c.step, c.kind)
			f.runAt(t, c.state, c.step, c.kind, "")
			c.check(t, f, apply(t, f))
		})
	}
}

// actionFunc adapts a function to engine.Action.
type actionFunc func(ctx context.Context, r *model.Run, cfg json.RawMessage) model.Outcome

func (f actionFunc) Run(ctx context.Context, r *model.Run, cfg json.RawMessage) model.Outcome {
	return f(ctx, r, cfg)
}

// R45: the job's context is cancelled (River shutting down) after the Meta
// call succeeded; T4b still records the outcome.
func TestStepWorker_FinishSurvivesCancelledJobContext(t *testing.T) {
	f := newFixture(t, "active", nil, defaultSteps)
	f.callable(t, model.StepGreeting, model.LimitPrivateReply)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sent := actionFunc(func(context.Context, *model.Run, json.RawMessage) model.Outcome {
		cancel() // the call went out; then the job context goes
		return model.Outcome{Kind: "Next"}
	})
	w := engine.NewStepWorker[engine.GreetingArgs](f.pool, f.clk, func(model.Step) engine.Action { return sent })
	job := &river.Job[engine.GreetingArgs]{Args: engine.GreetingArgs{StepArgs: engine.StepArgs{RunID: f.run.ID, Attempt: 1}}}
	if err := w.Work(ctx, job); err != nil {
		t.Fatalf("Work = %v, want nil", err)
	}
	if got := f.load(t); got.State != model.StateWaiting {
		t.Fatalf("run = %+v, want Waiting (T4b recorded)", got)
	}
	if st, _ := f.ledgerRow(t, model.StepGreeting, 1); st != "sent" {
		t.Fatalf("ledger = %q, want sent", st)
	}
}
