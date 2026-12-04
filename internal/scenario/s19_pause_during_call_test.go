package scenario

import (
	"testing"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/model"
)

// TestS19_PauseDuringCall: the workflow is paused while a greeting is in
// Calling; the call is recorded and the next step goes to Held.
func TestS19_PauseDuringCall(t *testing.T) {
	w, _, wf := dmGreetingSetup(t) // a DM greeting has no button, so the run moves on
	run := w.RunOf(wf, "ann")
	finish := w.StartStep(run.ID)
	if err := engine.Pause(w.Ctx, w.Pool, w.Clock, wf); err != nil {
		t.Fatal(err)
	}
	finish()

	got := w.RunOf(wf, "ann")
	if got.State != model.StateHeld || got.Step != model.StepFollowCheck {
		t.Fatalf("run = %+v, want Held on follow_check", got)
	}
	l := w.Ledger(run.ID)
	if len(l) != 1 || l[0].Step != model.StepGreeting || l[0].State != "sent" {
		t.Fatalf("ledger = %+v, want greeting sent", l)
	}
}
