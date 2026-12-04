package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// sentWaiting records step as sent at the run's current attempt and leaves the
// run Waiting on it, as T4b will once Task 9 sends it.
func (w *World) sentWaiting(runID int64, step model.Step) {
	w.T.Helper()
	w.exec(`UPDATE runs SET state = 'Waiting', step = $2, button_sent_at = $3, call_started_at = NULL WHERE id = $1`,
		runID, step, w.Clock.Now())
	w.exec(`INSERT INTO run_steps (run_id, step, attempt, state, done_at)
		SELECT id, $2, attempt, 'sent', $3 FROM runs WHERE id = $1`, runID, step, w.Clock.Now())
}

// sameRun fails unless the run's state, step, attempt and limit kind are unchanged.
func sameRun(t *testing.T, before, after model.Run) {
	t.Helper()
	if after.State != before.State || after.Step != before.Step || after.Attempt != before.Attempt ||
		after.LimitKind != before.LimitKind || !after.DueAt.Equal(before.DueAt) {
		t.Fatalf("run changed:\nbefore %+v\nafter  %+v", before, after)
	}
}

// TestS08_DoubleTap: the second tap on the greeting button changes nothing.
func TestS08_DoubleTap(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{})
	w.Comment(acct, media, "ann", "link")
	run := w.RunOf(wf, "ann")
	w.sentWaiting(run.ID, model.StepGreeting)

	w.Clock.Advance(time.Minute)
	w.Tap(acct, "ann", w.Payload(run.ID, model.StepGreeting))
	first := w.RunOf(wf, "ann")
	if first.State != model.StateQueued || first.Step != model.StepFollowCheck || first.Attempt != 2 {
		t.Fatalf("after first tap: %+v, want Queued on follow_check, attempt 2", first)
	}

	w.Clock.Advance(time.Second)
	w.Tap(acct, "ann", w.Payload(run.ID, model.StepGreeting))
	sameRun(t, first, w.RunOf(wf, "ann"))
	if calls := w.Meta.Calls(); len(calls) != 0 {
		t.Fatalf("Meta calls = %+v, want none", calls)
	}
	if n := len(w.Ledger(run.ID)); n != 1 {
		t.Fatalf("ledger rows = %d, want 1 (greeting sent)", n)
	}
	t.Run("one follow check total", func(t *testing.T) {
		w.RunFor(time.Minute)
		var checks int
		for _, c := range w.Meta.Calls() {
			if c.Kind == metafake.KindFollowCheck {
				checks++
			}
		}
		if checks != 1 {
			t.Fatalf("follow checks = %d, want 1 (calls %+v)", checks, w.Meta.Calls())
		}
	})
}
