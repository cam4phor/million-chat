package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/model"
)

// TestS31_DMAnswersFollowAsk: a DM "LINK" while waiting on the follow ask
// counts as its answer: the link goes next.
func TestS31_DMAnswersFollowAsk(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{DMKeyword: "LINK"})
	w.Comment(acct, media, "ann", "link")
	run := w.RunOf(wf, "ann")
	w.exec(`UPDATE runs SET step = 'follow_ask' WHERE id = $1`, run.ID)
	w.sentWaiting(run.ID, model.StepFollowAsk)

	w.Clock.Advance(time.Minute)
	w.DM(acct, "ann", "ok LINK please")
	after := w.RunOf(wf, "ann")
	if after.State != model.StateQueued || after.Step != model.StepLink {
		t.Fatalf("run = %+v, want Queued on link", after)
	}
	if w.RunCount() != 1 {
		t.Fatalf("runs = %d, want 1", w.RunCount())
	}
	t.Run("link sent", func(t *testing.T) {
		t.Skip("needs Task 9 and Task 10")
		w.RunFor(time.Minute)
	})
}
