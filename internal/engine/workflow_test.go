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
