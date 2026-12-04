package scenario

import (
	"testing"
	"time"
)

// TestS17_RepeatAfterDone: a comment after the run is Done changes nothing.
func TestS17_RepeatAfterDone(t *testing.T) {
	w, acct, wf, media, first := repeatSetup(t)
	run := w.RunOf(wf, "ann")
	w.exec(`UPDATE runs SET state = 'Done' WHERE id = $1`, run.ID)
	w.exec(`INSERT INTO run_steps (run_id, step, attempt, state, done_at) VALUES ($1, 'link', 1, 'sent', $2)`,
		run.ID, w.Clock.Now())
	second := w.Comment(acct, media, "ann", "LINK")
	if got := w.Outcome(second); got != "repeat" {
		t.Fatalf("outcome = %q, want repeat", got)
	}
	after := w.RunOf(wf, "ann")
	if *after.CommentID != first || after.State != "Done" || after.Attempt != 1 {
		t.Fatalf("run changed: %+v", after)
	}
	t.Run("no call", func(t *testing.T) {
		w.RunFor(time.Minute)
		if calls := w.Meta.Calls(); len(calls) != 0 {
			t.Fatalf("calls = %+v, want none", calls)
		}
	})
}
