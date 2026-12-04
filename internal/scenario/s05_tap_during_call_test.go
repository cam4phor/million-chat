package scenario

import (
	"testing"

	"github.com/million-chat/mc/internal/model"
)

// TestS05_TapDuringCall: a tap on the greeting while its call is in progress
// moves the run on; the late T4b then changes nothing.
func TestS05_TapDuringCall(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{})
	w.Comment(acct, media, "ann", "link")
	run := w.RunOf(wf, "ann")
	finish := w.StartStep(run.ID)
	if got := w.RunOf(wf, "ann"); got.State != model.StateCalling {
		t.Fatalf("run = %+v, want Calling", got)
	}

	w.Tap(acct, "ann", w.Payload(run.ID, model.StepGreeting))
	tapped := w.RunOf(wf, "ann")
	if tapped.State != model.StateQueued || tapped.Step != model.StepFollowCheck || tapped.Attempt != 2 {
		t.Fatalf("run = %+v, want Queued on follow_check, attempt 2", tapped)
	}

	finish()
	sameRun(t, tapped, w.RunOf(wf, "ann"))
	l := w.Ledger(run.ID)
	if len(l) != 1 || l[0].Step != model.StepGreeting || l[0].State != "sent" || l[0].Attempt != 1 {
		t.Fatalf("ledger = %+v, want greeting sent at attempt 1 only", l)
	}
}
