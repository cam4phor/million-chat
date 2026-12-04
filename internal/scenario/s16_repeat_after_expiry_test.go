package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta/metafake"
)

// TestS16_RepeatAfterExpiry: a run that expired by deadline before the link
// restarts at the greeting for the new comment, attempt + 1.
func TestS16_RepeatAfterExpiry(t *testing.T) {
	t.Run("expired by deadline restarts", func(t *testing.T) {
		w, acct, wf, media, _ := repeatSetup(t)
		run := w.RunOf(wf, "ann")
		w.exec(`UPDATE runs SET state = 'Expired', expired_by = 'deadline' WHERE id = $1`, run.ID)
		w.Clock.Advance(time.Hour)
		restartAt := w.Clock.Now()
		second := w.Comment(acct, media, "ann", "LINK")
		after := w.RunOf(wf, "ann")
		if after.CommentID == nil || *after.CommentID != second || after.Attempt != 2 ||
			after.Step != "greeting" || after.State != "Queued" || after.ExpiredBy != "" ||
			!after.CreatedAt.Equal(restartAt) {
			t.Fatalf("run = %+v", after)
		}
		if got := w.Outcome(second); got != "matched" {
			t.Fatalf("outcome = %q, want matched", got)
		}
		t.Run("second private reply", func(t *testing.T) {
			w.RunFor(time.Minute)
			calls := w.Meta.Calls()
			if len(calls) != 1 || calls[0].Kind != metafake.KindPrivateReply || calls[0].CommentID != second {
				t.Fatalf("calls = %+v, want one private reply to %s", calls, second)
			}
			l := w.Ledger(run.ID)
			if len(l) != 1 || l[0].Step != "greeting" || l[0].Attempt != 2 || l[0].State != "sent" {
				t.Fatalf("ledger = %+v, want greeting sent at attempt 2", l)
			}
		})
	})

	t.Run("failed restarts", func(t *testing.T) {
		w, acct, wf, media, _ := repeatSetup(t)
		run := w.RunOf(wf, "ann")
		w.exec(`UPDATE runs SET state = 'Failed' WHERE id = $1`, run.ID)
		w.Clock.Advance(time.Hour)
		second := w.Comment(acct, media, "ann", "LINK")
		if after := w.RunOf(wf, "ann"); *after.CommentID != second || after.Attempt != 2 || after.State != "Queued" ||
			!after.CreatedAt.After(run.CreatedAt) {
			t.Fatalf("run = %+v", after)
		}
	})

	t.Run("expired by unpublish is a repeat", func(t *testing.T) {
		w, acct, wf, media, first := repeatSetup(t)
		run := w.RunOf(wf, "ann")
		w.exec(`UPDATE runs SET state = 'Expired', expired_by = 'unpublish' WHERE id = $1`, run.ID)
		second := w.Comment(acct, media, "ann", "LINK")
		if got := w.Outcome(second); got != "repeat" {
			t.Fatalf("outcome = %q, want repeat", got)
		}
		if after := w.RunOf(wf, "ann"); *after.CommentID != first || after.Attempt != 1 {
			t.Fatalf("run = %+v", after)
		}
	})

	t.Run("expired after the link was sent is a repeat", func(t *testing.T) {
		w, acct, wf, media, first := repeatSetup(t)
		run := w.RunOf(wf, "ann")
		w.exec(`UPDATE runs SET state = 'Expired', expired_by = 'deadline' WHERE id = $1`, run.ID)
		w.exec(`INSERT INTO run_steps (run_id, step, attempt, state, done_at) VALUES ($1, 'link', 1, 'uncertain', $2)`,
			run.ID, w.Clock.Now())
		second := w.Comment(acct, media, "ann", "LINK")
		if got := w.Outcome(second); got != "repeat" {
			t.Fatalf("outcome = %q, want repeat", got)
		}
		if after := w.RunOf(wf, "ann"); *after.CommentID != first || after.Attempt != 1 {
			t.Fatalf("run = %+v", after)
		}
	})
}
