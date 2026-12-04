package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/dispatch"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// TestS29_WorkerDiesLink: the worker dies in the link call (finish is never
// called). After 2 minutes the sweeper fails the run with the link recorded
// uncertain, and the link is never sent a second time.
func TestS29_WorkerDiesLink(t *testing.T) {
	w, _, wf, runID := linkQueued(t)
	_ = w.StartStep(runID) // T4a ran; the call never finishes

	w.RunFor(3 * time.Minute)
	run := w.RunOf(wf, "ann")
	if run.State != model.StateFailed {
		t.Fatalf("run = %+v, want Failed", run)
	}
	l := w.Ledger(runID)
	if last := l[len(l)-1]; last.Step != model.StepLink || last.State != "uncertain" {
		t.Fatalf("ledger = %+v, want link uncertain", l)
	}
	for _, k := range w.callKinds() {
		if k == metafake.KindSendDM {
			t.Fatalf("calls = %v, want no link call", w.callKinds())
		}
	}
}

// TestSweep_DispatchedStuck: a run Dispatched for 3 minutes whose job never
// ran goes back to Queued with attempt + 1 and the same created_at.
func TestSweep_DispatchedStuck(t *testing.T) {
	w, _, wf, runID := linkQueued(t)
	before := w.RunOf(wf, "ann")
	if err := dispatchTick(w); err != nil {
		t.Fatal(err)
	}
	if got := w.RunOf(wf, "ann"); got.State != model.StateDispatched {
		t.Fatalf("run = %+v, want Dispatched", got)
	}

	w.Clock.Advance(time.Minute)
	w.sweep()
	if got := w.RunOf(wf, "ann"); got.State != model.StateDispatched {
		t.Fatalf("after 1 min: %+v, want still Dispatched", got)
	}

	w.Clock.Advance(2 * time.Minute)
	w.sweep()
	got := w.RunOf(wf, "ann")
	if got.State != model.StateQueued || got.Attempt != before.Attempt+1 || got.ID != runID ||
		!got.CreatedAt.Equal(before.CreatedAt) {
		t.Fatalf("run = %+v, want Queued, attempt %d, created_at %v", got, before.Attempt+1, before.CreatedAt)
	}

	// The job the dispatcher inserted for attempt 1 now runs: T4a ignores it.
	w.workStepJobs()
	if after := w.RunOf(wf, "ann"); after.State != model.StateQueued || after.Attempt != got.Attempt {
		t.Fatalf("after the stale job: %+v, want unchanged", after)
	}
	if calls := w.Meta.Calls(); len(calls) != 0 {
		t.Fatalf("calls = %+v, want none", calls)
	}
}

// dispatchTick runs one dispatcher tick without working the jobs it inserts.
func dispatchTick(w *World) error {
	return dispatch.Tick(w.Ctx, w.Pool, w.Clock, w.River, StepWorkers)
}
