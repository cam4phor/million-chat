package engine_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/store"
)

// TestEnqueue_WaitsForWorkflowLock (R36b): while a workflow operation holds
// the workflow row, Enqueue's status read waits, then sees the new status, so
// a run cannot be placed Queued during a pause.
func TestEnqueue_WaitsForWorkflowLock(t *testing.T) {
	f := newFixture(t, "active", nil, `[{"kind":"greeting","config":{}},{"kind":"follow_gate","config":{}},{"kind":"link","config":{}}]`)
	ctx := context.Background()
	op, err := f.pool.Begin(ctx) // stands in for Pause mid-transaction
	if err != nil {
		t.Fatal(err)
	}
	defer op.Rollback(ctx)
	if _, err := op.Exec(ctx, `UPDATE workflows SET status = 'paused' WHERE id = $1`, f.run.WorkflowID); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		done <- store.InTx(ctx, f.pool, func(tx pgx.Tx) error {
			return engine.Enqueue(ctx, tx, f.clk, &f.run, model.StepGreeting)
		})
	}()
	select {
	case err := <-done:
		t.Fatalf("Enqueue returned while the workflow was locked: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := op.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, state, _, _, _ := f.stored(t); state != "Held" {
		t.Fatalf("state = %s, want Held", state)
	}
}

func TestEnqueue_UnpublishedExpires(t *testing.T) {
	f := newFixture(t, "unpublished", nil, `[{"kind":"greeting","config":{}},{"kind":"link","config":{}}]`)
	f.enqueue(t, model.StepGreeting)
	if _, state, _, _, _ := f.stored(t); state != "Expired" {
		t.Fatalf("state = %s, want Expired", state)
	}
	if got := f.load(t); got.ExpiredBy != "unpublish" {
		t.Fatalf("expired_by = %q, want unpublish", got.ExpiredBy)
	}
}

func TestWorkflowOps_RepeatAndOtherStatesAreNoOps(t *testing.T) {
	f := newFixture(t, "active", nil, `[{"kind":"greeting","config":{}},{"kind":"link","config":{}}]`)
	ctx := context.Background()
	wf := f.run.WorkflowID
	status := func() string {
		var s string
		if err := f.pool.QueryRow(ctx, `SELECT status FROM workflows WHERE id = $1`, wf).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(engine.Resume(ctx, f.pool, f.clk, wf)) // active: no-op
	if status() != "active" {
		t.Fatalf("status = %s", status())
	}
	must(engine.Pause(ctx, f.pool, f.clk, wf))
	must(engine.Pause(ctx, f.pool, f.clk, wf))
	if status() != "paused" {
		t.Fatalf("status = %s", status())
	}
	must(engine.Unpublish(ctx, f.pool, f.clk, wf))
	must(engine.Resume(ctx, f.pool, f.clk, wf)) // unpublished: no-op
	must(engine.Pause(ctx, f.pool, f.clk, wf))  // unpublished: no-op
	if status() != "unpublished" {
		t.Fatalf("status = %s, want unpublished", status())
	}
	if err := engine.Pause(ctx, f.pool, f.clk, wf+999); err == nil {
		t.Fatal("unknown workflow: want error")
	}
}

// holdRun locks the run row in a separate transaction, as a router tap or a
// stale step job does, and returns the function that releases it.
func holdRun(t *testing.T, f *fixture) (release func()) {
	t.Helper()
	ctx := context.Background()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM runs WHERE id = $1 FOR UPDATE`, f.run.ID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) }) // a failed test must not leave the lock held
	return func() {
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// opWhileRunLocked runs op in a goroutine while the run row is locked
// elsewhere, checks op is still waiting, releases the lock and waits for op.
func opWhileRunLocked(t *testing.T, f *fixture, op func() error) {
	t.Helper()
	release := holdRun(t, f)
	done := make(chan error, 1)
	go func() { done <- op() }()
	select {
	case err := <-done:
		t.Fatalf("operation finished while the run was locked (err=%v): the run was skipped", err)
	case <-time.After(300 * time.Millisecond):
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestResume_WaitsForLockedHeldRun(t *testing.T) {
	f := newFixture(t, "paused", nil, `[{"kind":"greeting","config":{}},{"kind":"link","config":{}}]`)
	opWhileRunLocked(t, f, func() error { return engine.Resume(context.Background(), f.pool, f.clk, f.run.WorkflowID) })
	if _, state, _, _, _ := f.stored(t); state != "Queued" {
		t.Fatalf("state = %s, want Queued", state)
	}
}

func TestUnpublish_WaitsForLockedWaitingRun(t *testing.T) {
	f := newFixture(t, "active", nil, `[{"kind":"greeting","config":{}},{"kind":"link","config":{}}]`)
	f.runAt(t, model.StateWaiting, model.StepGreeting, model.LimitPrivateReply, "")
	opWhileRunLocked(t, f, func() error { return engine.Unpublish(context.Background(), f.pool, f.clk, f.run.WorkflowID) })
	got := f.load(t)
	if got.State != model.StateExpired || got.ExpiredBy != "unpublish" {
		t.Fatalf("run = %+v, want Expired by unpublish", got)
	}
}

// A crash after transaction 1 committed leaves the workflow at the target
// status with its runs not moved; a repeated call finishes the job (R37).
func TestWorkflowOps_RepeatFinishesAfterCrash(t *testing.T) {
	ctx := context.Background()
	steps := `[{"kind":"greeting","config":{}},{"kind":"link","config":{}}]`
	cases := []struct {
		name, from, to, runState, want string
		op                             func(*fixture) error
	}{
		{"pause", "active", "paused", "Queued", "Held", func(f *fixture) error { return engine.Pause(ctx, f.pool, f.clk, f.run.WorkflowID) }},
		{"resume", "paused", "active", "Held", "Queued", func(f *fixture) error { return engine.Resume(ctx, f.pool, f.clk, f.run.WorkflowID) }},
		{"unpublish", "active", "unpublished", "Queued", "Expired", func(f *fixture) error { return engine.Unpublish(ctx, f.pool, f.clk, f.run.WorkflowID) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, c.from, nil, steps)
			if _, err := f.pool.Exec(ctx, `UPDATE runs SET state = $2 WHERE id = $1`, f.run.ID, c.runState); err != nil {
				t.Fatal(err)
			}
			if _, err := f.pool.Exec(ctx, `UPDATE workflows SET status = $2 WHERE id = $1`, f.run.WorkflowID, c.to); err != nil {
				t.Fatal(err)
			}
			if err := c.op(f); err != nil {
				t.Fatal(err)
			}
			if _, state, _, _, _ := f.stored(t); state != c.want {
				t.Fatalf("state = %s, want %s", state, c.want)
			}
		})
	}
}
