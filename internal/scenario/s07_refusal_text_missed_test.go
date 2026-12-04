package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// TestS07_RefusalTextMissed: the retry's refusal has text we do not
// recognise → Failed; the person's tap on the delivered greeting repairs it.
func TestS07_RefusalTextMissed(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{})
	w.Meta.Script(metafake.KindPrivateReply, "ann",
		&meta.GraphError{HTTPStatus: 500, Code: 1},
		&meta.GraphError{HTTPStatus: 400, Code: -1, Message: "other text"})
	w.Comment(acct, media, "ann", "link")
	w.RunFor(time.Minute)

	run := w.RunOf(wf, "ann")
	if run.State != model.StateFailed {
		t.Fatalf("run = %+v, want Failed", run)
	}
	w.Tap(acct, "ann", w.Payload(run.ID, model.StepGreeting))
	got := w.RunOf(wf, "ann")
	if got.Step != model.StepFollowCheck || got.State != model.StateQueued {
		t.Fatalf("run = %+v, want Queued on follow_check", got)
	}
	l := w.Ledger(run.ID)
	if last := l[len(l)-1]; last.Step != model.StepGreeting || last.Attempt != 2 || last.State != "sent" {
		t.Fatalf("ledger = %+v, want greeting attempt 2 sent after the tap", l)
	}
}
