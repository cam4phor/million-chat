package scenario

import "testing"

// TestS32_DMDuringGreetingCall: a DM "LINK" while the greeting call is in
// progress changes nothing; the call's own result decides.
func TestS32_DMDuringGreetingCall(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{DMKeyword: "LINK"})
	w.Comment(acct, media, "ann", "link")
	run := w.RunOf(wf, "ann")
	// StartStep is wired in Task 9; set the state it would leave.
	w.exec(`UPDATE runs SET state = 'Calling', call_started_at = $2 WHERE id = $1`, run.ID, w.Clock.Now())
	before := w.RunOf(wf, "ann")

	w.DM(acct, "ann", "LINK")
	sameRun(t, before, w.RunOf(wf, "ann"))
	if n := len(w.Ledger(run.ID)); n != 0 {
		t.Fatalf("ledger rows = %d, want 0", n)
	}
	t.Run("finish leaves Waiting with button", func(t *testing.T) {
		t.Skip("needs Task 9")
		w.StartStep(run.ID)()
	})
}
