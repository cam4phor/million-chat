package scenario

import (
	"testing"
	"time"
)

// TestS34_RepeatResend: a greeting sent 2 h ago and not tapped is sent once
// more to the new comment; a third comment is a repeat.
func TestS34_RepeatResend(t *testing.T) {
	w, acct, wf, media, first := repeatSetup(t)
	run := w.RunOf(wf, "ann")
	// Simulate "greeting sent 2 h ago" (the send arrives with Task 9).
	sentAt := w.Clock.Now().Add(-2 * time.Hour)
	w.exec(`UPDATE runs SET state = 'Waiting', step = 'greeting', button_sent_at = $2 WHERE id = $1`, run.ID, sentAt)

	second := w.Comment(acct, media, "ann", "LINK")
	if got := w.Outcome(second); got != "repeat_resent" {
		t.Fatalf("outcome = %q, want repeat_resent", got)
	}
	after := w.RunOf(wf, "ann")
	if *after.CommentID != second || !after.GreetingResent || after.Attempt != 2 ||
		after.Step != "greeting" || after.State != "Queued" {
		t.Fatalf("run = %+v (first comment %s)", after, first)
	}

	// The resent greeting goes out (Task 9); a third comment is a repeat.
	w.exec(`UPDATE runs SET state = 'Waiting', button_sent_at = $2 WHERE id = $1`, run.ID, sentAt)
	third := w.Comment(acct, media, "ann", "LINK")
	if got := w.Outcome(third); got != "repeat" {
		t.Fatalf("third outcome = %q, want repeat", got)
	}
	if again := w.RunOf(wf, "ann"); *again.CommentID != second || again.Attempt != 2 {
		t.Fatalf("run changed: %+v", again)
	}

	t.Run("second private reply", func(t *testing.T) {
		t.Skip("needs Task 9")
	})
	t.Run("tap on the first button", func(t *testing.T) {
		t.Skip("needs Task 8 and Task 9: tap routing and advance")
		w.Tap(acct, "ann", w.Payload(run.ID, "greeting"))
	})
}
