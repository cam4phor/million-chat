package scenario

import (
	"testing"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/model"
)

// TestS20_TapWhilePaused: a greeting tap while the workflow is paused records
// the greeting sent and holds the run on the next step.
func TestS20_TapWhilePaused(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{})
	w.Comment(acct, media, "ann", "link")
	run := w.RunOf(wf, "ann")
	w.sentWaiting(run.ID, model.StepGreeting)
	if err := engine.Pause(w.Ctx, w.Pool, w.Clock, wf); err != nil {
		t.Fatal(err)
	}

	w.Tap(acct, "ann", w.Payload(run.ID, model.StepGreeting))
	after := w.RunOf(wf, "ann")
	if after.State != model.StateHeld || after.Step != model.StepFollowCheck {
		t.Fatalf("run = %+v, want Held on follow_check", after)
	}
	l := w.Ledger(run.ID)
	if len(l) != 1 || l[0].Step != model.StepGreeting || l[0].State != "sent" || l[0].Attempt != 1 {
		t.Fatalf("ledger = %+v, want greeting sent at attempt 1", l)
	}
}
