package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// TestS06_RetryAlreadyReplied: the private reply returns code 1 (it was
// delivered); the retry gets "already has a reply", which counts as sent.
func TestS06_RetryAlreadyReplied(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{})
	w.Meta.Script(metafake.KindPrivateReply, "ann",
		&meta.GraphError{HTTPStatus: 500, Code: 1, Message: "An unknown error occurred"},
		&meta.GraphError{HTTPStatus: 400, Code: -1, Message: "This comment already has a reply"})
	w.Comment(acct, media, "ann", "link")
	w.RunFor(time.Minute)

	run := w.RunOf(wf, "ann")
	if run.State != model.StateWaiting || run.Step != model.StepGreeting || run.Attempt != 2 {
		t.Fatalf("run = %+v, want Waiting on greeting, attempt 2", run)
	}
	l := w.Ledger(run.ID)
	if len(l) != 2 || l[0].State != "failed" || l[0].Code != 1 || l[1].Attempt != 2 || l[1].State != "sent" {
		t.Fatalf("ledger = %+v, want greeting failed (1) then sent at attempt 2", l)
	}
	if n := len(w.Meta.Calls()); n != 2 {
		t.Fatalf("calls = %d, want 2", n)
	}

	// The person taps the button of the first (delivered) reply.
	w.Tap(acct, "ann", w.Payload(run.ID, model.StepGreeting))
	if got := w.RunOf(wf, "ann"); got.Step != model.StepFollowCheck || got.State != model.StateQueued {
		t.Fatalf("run = %+v, want Queued on follow_check", got)
	}
}
