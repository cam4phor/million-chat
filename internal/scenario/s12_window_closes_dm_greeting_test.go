package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/model"
)

// TestS12_WindowClosesDMGreeting: a greeting waiting on the Send API row when
// the window closes goes back to the private_reply line, place kept; if
// commented_at + 6.5 days has passed too, it expires.
func TestS12_WindowClosesDMGreeting(t *testing.T) {
	t.Run("back to the private reply line", func(t *testing.T) {
		w, _, wf := dmGreetingSetup(t)
		before := w.RunOf(wf, "ann")
		w.Clock.Advance(time.Minute)
		w.exec(`UPDATE contacts SET window_until = $2 WHERE id = $1`, before.ContactID, w.Clock.Now().Add(-time.Second))
		w.sweep()

		got := w.RunOf(wf, "ann")
		if got.State != model.StateQueued || got.Step != model.StepGreeting || got.LimitKind != model.LimitPrivateReply ||
			!got.CreatedAt.Equal(before.CreatedAt) {
			t.Fatalf("run = %+v, want Queued greeting on private_reply, created_at %v", got, before.CreatedAt)
		}
	})

	t.Run("expired when the comment is too old", func(t *testing.T) {
		w, _, wf := dmGreetingSetup(t)
		before := w.RunOf(wf, "ann")
		w.exec(`UPDATE contacts SET window_until = $2 WHERE id = $1`, before.ContactID, w.Clock.Now().Add(-time.Second))
		w.exec(`UPDATE comments SET commented_at = $2 WHERE comment_id = $1`, *before.CommentID,
			w.Clock.Now().Add(-157*time.Hour))
		w.sweep()

		got := w.RunOf(wf, "ann")
		if got.State != model.StateExpired || got.ExpiredBy != "deadline" {
			t.Fatalf("run = %+v, want Expired by deadline", got)
		}
	})
}
