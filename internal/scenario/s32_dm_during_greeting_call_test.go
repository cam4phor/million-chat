package scenario

import (
	"testing"

	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// TestS32_DMDuringGreetingCall: a DM "LINK" while the greeting call is in
// progress changes nothing; the call's own result decides.
func TestS32_DMDuringGreetingCall(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{DMKeyword: "LINK"})
	w.Comment(acct, media, "ann", "link")
	run := w.RunOf(wf, "ann")
	finish := w.StartStep(run.ID)
	before := w.RunOf(wf, "ann")

	w.DM(acct, "ann", "LINK")
	sameRun(t, before, w.RunOf(wf, "ann"))
	if n := len(w.Ledger(run.ID)); n != 0 {
		t.Fatalf("ledger rows = %d, want 0", n)
	}
	t.Run("finish leaves Waiting with button", func(t *testing.T) {
		finish()
		if got := w.RunOf(wf, "ann"); got.State != model.StateWaiting || got.Step != model.StepGreeting {
			t.Fatalf("run = %+v, want Waiting on greeting", got)
		}
		calls := w.Meta.Calls()
		if len(calls) != 1 || calls[0].Kind != metafake.KindPrivateReply || len(calls[0].Buttons) != 1 ||
			calls[0].Buttons[0].Payload != w.Payload(run.ID, model.StepGreeting) {
			t.Fatalf("calls = %+v, want one private reply with the tap button", calls)
		}
	})
}
