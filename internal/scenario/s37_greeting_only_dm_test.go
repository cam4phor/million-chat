package scenario

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/model"
)

// TestS37_GreetingOnlyDM: on a greeting-only workflow, a DM keyword on a run
// that Expired before the link has no step to start: nothing changes and the
// run stays Expired. A later comment restarts it (T2), outcome matched.
func TestS37_GreetingOnlyDM(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{Keywords: []string{"LINK"}, DMKeyword: "LINK", Steps: []model.StepSpec{
		{Kind: "greeting", Config: json.RawMessage(`{"text":"Hi!","button_title":"Send"}`)},
	}})
	w.Comment(acct, media, "ann", "LINK")
	run := w.RunOf(wf, "ann")
	w.exec(`UPDATE runs SET state = 'Expired', expired_by = 'deadline' WHERE id = $1`, run.ID)
	before := w.RunOf(wf, "ann")

	w.Clock.Advance(time.Hour)
	w.DM(acct, "ann", "LINK")
	if got := w.RunOf(wf, "ann"); got.State != model.StateExpired || got.Attempt != before.Attempt ||
		got.ExpiredBy != "deadline" || !got.CreatedAt.Equal(before.CreatedAt) {
		t.Fatalf("run = %+v, want unchanged %+v", got, before)
	}

	w.Clock.Advance(time.Hour)
	restartAt := w.Clock.Now()
	second := w.Comment(acct, media, "ann", "LINK")
	if got := w.Outcome(second); got != "matched" {
		t.Fatalf("outcome = %q, want matched", got)
	}
	after := w.RunOf(wf, "ann")
	if after.CommentID == nil || *after.CommentID != second || after.Attempt != before.Attempt+1 ||
		after.Step != model.StepGreeting || after.State != model.StateQueued || after.ExpiredBy != "" ||
		!after.CreatedAt.Equal(restartAt) {
		t.Fatalf("run = %+v, want restarted on the greeting", after)
	}
}
