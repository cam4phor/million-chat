package engine_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/model"
)

func (f *fixture) replay(t *testing.T) error {
	t.Helper()
	err := engine.Replay(context.Background(), f.pool, f.clk, f.run.ID)
	if err == nil {
		f.run = f.load(t)
	}
	return err
}

func (f *fixture) workspace(t *testing.T) int64 {
	t.Helper()
	var ws int64
	if err := f.pool.QueryRow(context.Background(), `SELECT workspace_id FROM ig_accounts WHERE id = $1`, f.run.IGAccountID).Scan(&ws); err != nil {
		t.Fatal(err)
	}
	return ws
}

// TestReplay_UncertainLink: a run Failed on an uncertain link is Queued on
// the link at attempt + 1, at the back of the line; the sent greeting and
// follow check are not entered again.
func TestReplay_UncertainLink(t *testing.T) {
	window := t0.Add(10 * time.Hour)
	f := newFixture(t, "active", &window, defaultSteps)
	f.addLedger(t, model.StepGreeting, 1, "sent")
	f.addLedger(t, model.StepFollowCheck, 2, "sent")
	f.addLedger(t, model.StepLink, 2, "uncertain")
	f.runAt(t, model.StateFailed, model.StepLink, model.LimitSendAPI, "")
	f.exec(t, `UPDATE runs SET attempt = 2 WHERE id = $1`, f.run.ID)
	f.run = f.load(t)

	if err := f.replay(t); err != nil {
		t.Fatal(err)
	}
	r := f.run
	if r.State != model.StateQueued || r.Step != model.StepLink || r.LimitKind != model.LimitSendAPI || r.Attempt != 3 {
		t.Fatalf("run = %+v, want Queued on link (send_api), attempt 3", r)
	}
	if !r.CreatedAt.Equal(t0) || !r.DueAt.Equal(t0) {
		t.Errorf("created_at %v due_at %v, want both now (back of the line)", r.CreatedAt, r.DueAt)
	}
	if got := f.ledger(t, model.StepGreeting, 3); got != "" {
		t.Errorf("greeting row at attempt 3 = %q, want none", got)
	}
}

// TestReplay_FirstFailedStep: the delivery check found no answer, so the
// greeting is uncertain: Replay goes back to the greeting, not the check.
func TestReplay_FirstFailedStep(t *testing.T) {
	f := newFixture(t, "active", nil, defaultSteps)
	f.addLedger(t, model.StepGreeting, 1, "uncertain")
	f.addLedger(t, model.StepDeliveryCheck, 1, "uncertain")
	f.runAt(t, model.StateFailed, model.StepDeliveryCheck, model.LimitConvRead, "")
	if err := f.replay(t); err != nil {
		t.Fatal(err)
	}
	if f.run.State != model.StateQueued || f.run.Step != model.StepGreeting || f.run.LimitKind != model.LimitPrivateReply || f.run.Attempt != 2 {
		t.Fatalf("run = %+v, want Queued on greeting (private_reply), attempt 2", f.run)
	}
}

// TestReplay_PausedGoesHeld: Replay enters the step through Enqueue, which
// holds it while the workflow is paused.
func TestReplay_PausedGoesHeld(t *testing.T) {
	f := newFixture(t, "paused", nil, defaultSteps)
	f.addLedger(t, model.StepGreeting, 1, "failed")
	f.runAt(t, model.StateFailed, model.StepGreeting, model.LimitPrivateReply, "")
	if err := f.replay(t); err != nil {
		t.Fatal(err)
	}
	if f.run.State != model.StateHeld || f.run.Step != model.StepGreeting {
		t.Fatalf("run = %+v, want Held on greeting", f.run)
	}
}

// TestReplay_ExpiredByDeadline: an Expired run is replayed at its current step.
func TestReplay_ExpiredByDeadline(t *testing.T) {
	f := newFixture(t, "active", nil, defaultSteps)
	f.runAt(t, model.StateExpired, model.StepGreeting, model.LimitPrivateReply, "deadline")
	if err := f.replay(t); err != nil {
		t.Fatal(err)
	}
	if f.run.State != model.StateQueued || f.run.Step != model.StepGreeting || f.run.ExpiredBy != "" || f.run.Attempt != 2 {
		t.Fatalf("run = %+v, want Queued on greeting, attempt 2, expired_by cleared", f.run)
	}
}

func TestReplay_ExpiredByUnpublish(t *testing.T) {
	f := newFixture(t, "active", nil, defaultSteps)
	f.runAt(t, model.StateExpired, model.StepGreeting, model.LimitPrivateReply, "unpublish")
	f.notReplayable(t)
}

func TestReplay_Done(t *testing.T) {
	f := newFixture(t, "active", nil, defaultSteps)
	f.runAt(t, model.StateDone, model.StepLink, model.LimitSendAPI, "")
	f.notReplayable(t)
}

// TestReplay_NotReplayable covers the other refusals: runs in progress, a
// run whose step to replay was sent (the button expired untapped), and a run
// of an unpublished workflow.
func TestReplay_NotReplayable(t *testing.T) {
	for _, st := range []model.State{model.StateQueued, model.StateHeld, model.StateDispatched, model.StateCalling, model.StateWaiting} {
		t.Run(string(st), func(t *testing.T) {
			f := newFixture(t, "active", nil, defaultSteps)
			f.runAt(t, st, model.StepGreeting, model.LimitPrivateReply, "")
			f.notReplayable(t)
		})
	}
	t.Run("expired after the button was sent", func(t *testing.T) {
		f := newFixture(t, "active", nil, defaultSteps)
		f.addLedger(t, model.StepGreeting, 1, "sent")
		f.runAt(t, model.StateExpired, model.StepGreeting, model.LimitPrivateReply, "deadline")
		f.notReplayable(t)
	})
	t.Run("contact deleted", func(t *testing.T) {
		f := newFixture(t, "active", nil, defaultSteps)
		f.runAt(t, model.StateExpired, model.StepGreeting, model.LimitPrivateReply, "")
		f.notReplayable(t)
	})
	t.Run("workflow unpublished", func(t *testing.T) {
		f := newFixture(t, "unpublished", nil, defaultSteps)
		f.addLedger(t, model.StepGreeting, 1, "failed")
		f.runAt(t, model.StateFailed, model.StepGreeting, model.LimitPrivateReply, "")
		f.notReplayable(t)
	})
}

// notReplayable checks Replay refuses and the run row is unchanged.
func (f *fixture) notReplayable(t *testing.T) {
	t.Helper()
	before := f.load(t)
	if err := engine.Replay(context.Background(), f.pool, f.clk, f.run.ID); !errors.Is(err, engine.ErrNotReplayable) {
		t.Fatalf("Replay = %v, want ErrNotReplayable", err)
	}
	if after := f.load(t); after.State != before.State || after.Attempt != before.Attempt || after.Step != before.Step {
		t.Fatalf("run changed: %+v -> %+v", before, after)
	}
}

func TestReplay_NoRun(t *testing.T) {
	f := newFixture(t, "active", nil, defaultSteps)
	if err := engine.Replay(context.Background(), f.pool, f.clk, f.run.ID+99); !errors.Is(err, engine.ErrNoRun) {
		t.Fatalf("Replay = %v, want ErrNoRun", err)
	}
}

func TestResetContact_Calling(t *testing.T) {
	f := newFixture(t, "active", nil, defaultSteps)
	f.runAt(t, model.StateCalling, model.StepGreeting, model.LimitPrivateReply, "")
	err := engine.ResetContact(context.Background(), f.pool, f.workspace(t), f.run.WorkflowID, f.run.ContactID)
	if !errors.Is(err, engine.ErrCallInProgress) {
		t.Fatalf("ResetContact = %v, want ErrCallInProgress", err)
	}
	if f.load(t).State != model.StateCalling {
		t.Fatal("run changed")
	}
}

// TestResetContact_Waiting: the run and its ledger go; the contact and the
// comment (with its outcome) stay.
func TestResetContact_Waiting(t *testing.T) {
	f := newFixture(t, "active", nil, defaultSteps)
	ctx := context.Background()
	f.exec(t, `INSERT INTO comments (comment_id, ig_account_id, media_id, contact_id, text, commented_at, received_at, outcome)
		VALUES ('c1', $1, 'm', $2, 'link', $3, $3, 'matched')`, f.run.IGAccountID, f.run.ContactID, t0)
	f.exec(t, `UPDATE runs SET comment_id = 'c1' WHERE id = $1`, f.run.ID)
	f.addLedger(t, model.StepGreeting, 1, "sent")
	f.exec(t, `INSERT INTO run_events (run_id, step, attempt, kind, code, at) VALUES ($1, 'greeting', 1, 'throttle', 4, $2)`, f.run.ID, t0)
	f.runAt(t, model.StateWaiting, model.StepGreeting, model.LimitPrivateReply, "")

	// Another workspace's id does not reach it.
	if err := engine.ResetContact(ctx, f.pool, f.workspace(t)+1, f.run.WorkflowID, f.run.ContactID); !errors.Is(err, engine.ErrNoRun) {
		t.Fatalf("ResetContact (other workspace) = %v, want ErrNoRun", err)
	}
	if err := engine.ResetContact(ctx, f.pool, f.workspace(t), f.run.WorkflowID, f.run.ContactID); err != nil {
		t.Fatal(err)
	}
	for sql, want := range map[string]int{
		`SELECT count(*) FROM runs`:                               0,
		`SELECT count(*) FROM run_steps`:                          0,
		`SELECT count(*) FROM run_events`:                         0,
		`SELECT count(*) FROM contacts`:                           1,
		`SELECT count(*) FROM comments WHERE outcome = 'matched'`: 1,
	} {
		var n int
		if err := f.pool.QueryRow(ctx, sql).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Errorf("%s = %d, want %d", sql, n, want)
		}
	}
	if err := engine.ResetContact(ctx, f.pool, f.workspace(t), f.run.WorkflowID, f.run.ContactID); !errors.Is(err, engine.ErrNoRun) {
		t.Fatalf("second reset = %v, want ErrNoRun", err)
	}
}

func (f *fixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}
