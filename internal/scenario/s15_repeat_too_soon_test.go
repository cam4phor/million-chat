package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta/metafake"
)

// repeatSetup makes a workflow with keyword LINK and ann's first comment.
func repeatSetup(t *testing.T) (w *World, acct, wf int64, media, first string) {
	t.Helper()
	w = New(t)
	acct = w.Account("creator")
	wf, media = w.Reel(acct, ReelOpts{Keywords: []string{"LINK"}})
	first = w.Comment(acct, media, "ann", "LINK")
	return
}

// TestS15_RepeatTooSoon: a second comment while the greeting is in line moves
// to the new comment; once sent less than 1 h ago, or in flight, it is a repeat.
func TestS15_RepeatTooSoon(t *testing.T) {
	t.Run("greeting queued moves", func(t *testing.T) {
		w, acct, wf, media, first := repeatSetup(t)
		before := w.RunOf(wf, "ann")
		w.Clock.Advance(10 * time.Minute)
		second := w.Comment(acct, media, "ann", "LINK pls")
		if got := w.Outcome(second); got != "repeat_moved" {
			t.Fatalf("outcome = %q, want repeat_moved", got)
		}
		after := w.RunOf(wf, "ann")
		if after.CommentID == nil || *after.CommentID != second {
			t.Fatalf("comment_id = %v, want %s (first was %s)", after.CommentID, second, first)
		}
		if !after.CreatedAt.Equal(before.CreatedAt) || after.State != "Queued" || after.Step != "greeting" || after.Attempt != 1 {
			t.Fatalf("run changed: before %+v after %+v", before, after)
		}
		if w.RunCount() != 1 {
			t.Fatalf("runs = %d, want 1", w.RunCount())
		}
		t.Run("one greeting total", func(t *testing.T) {
			w.RunFor(time.Minute)
			calls := w.Meta.Calls()
			if len(calls) != 1 || calls[0].Kind != metafake.KindPrivateReply || calls[0].CommentID != second {
				t.Fatalf("calls = %+v, want one private reply to %s", calls, second)
			}
		})
	})

	t.Run("greeting sent 30 min ago is a repeat", func(t *testing.T) {
		w, acct, wf, media, first := repeatSetup(t)
		run := w.RunOf(wf, "ann")
		w.exec(`UPDATE runs SET state = 'Waiting', step = 'greeting', button_sent_at = $2 WHERE id = $1`,
			run.ID, w.Clock.Now().Add(-30*time.Minute))
		second := w.Comment(acct, media, "ann", "LINK")
		if got := w.Outcome(second); got != "repeat" {
			t.Fatalf("outcome = %q, want repeat", got)
		}
		after := w.RunOf(wf, "ann")
		if *after.CommentID != first || after.State != "Waiting" || after.Attempt != 1 || after.GreetingResent {
			t.Fatalf("run changed: %+v", after)
		}
	})

	t.Run("greeting in Calling is a repeat", func(t *testing.T) {
		w, acct, wf, media, first := repeatSetup(t)
		run := w.RunOf(wf, "ann")
		// StartStep is wired in Task 9; set the state it would leave.
		w.exec(`UPDATE runs SET state = 'Calling', call_started_at = $2 WHERE id = $1`, run.ID, w.Clock.Now())
		second := w.Comment(acct, media, "ann", "LINK")
		if got := w.Outcome(second); got != "repeat" {
			t.Fatalf("outcome = %q, want repeat", got)
		}
		after := w.RunOf(wf, "ann")
		if *after.CommentID != first || after.State != "Calling" {
			t.Fatalf("run changed: %+v", after)
		}
	})
}
