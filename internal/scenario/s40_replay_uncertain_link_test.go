package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// TestS40_ReplayUncertainLink: the link call returns code 1, so the link is
// "delivery uncertain" and the run Failed. The creator's Replay sends only
// the link again, as a new attempt; the greeting and follow check are not
// repeated.
func TestS40_ReplayUncertainLink(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{})
	w.Comment(acct, media, "ann", "link")
	w.RunFor(time.Minute)
	run := w.RunOf(wf, "ann")
	w.Meta.Script(metafake.KindSendDM, "ann", &meta.GraphError{HTTPStatus: 500, Code: 1, Message: "unknown error"})
	w.Tap(acct, "ann", w.Payload(run.ID, model.StepGreeting))
	w.RunFor(time.Minute)
	failed := w.RunOf(wf, "ann")
	if failed.State != model.StateFailed || failed.Step != model.StepLink {
		t.Fatalf("run = %+v, want Failed on link", failed)
	}

	if err := engine.Replay(w.Ctx, w.Pool, w.Clock, run.ID); err != nil {
		t.Fatal(err)
	}
	replayed := w.RunOf(wf, "ann")
	if replayed.State != model.StateQueued || replayed.Step != model.StepLink || replayed.Attempt != failed.Attempt+1 {
		t.Fatalf("after replay: %+v, want Queued on link, attempt %d", replayed, failed.Attempt+1)
	}
	w.RunFor(time.Minute)
	if got := w.RunOf(wf, "ann"); got.State != model.StateDone {
		t.Fatalf("run = %+v, want Done", got)
	}
	want := []metafake.CallKind{metafake.KindPrivateReply, metafake.KindFollowCheck, metafake.KindSendDM, metafake.KindSendDM}
	if got := w.callKinds(); !sameKinds(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	l := w.Ledger(run.ID)
	if last := l[len(l)-1]; last.Step != model.StepLink || last.State != "sent" || last.Attempt != replayed.Attempt {
		t.Fatalf("ledger = %+v, want link sent at attempt %d last", l, replayed.Attempt)
	}

	// A Done run is not replayed.
	if err := engine.Replay(w.Ctx, w.Pool, w.Clock, run.ID); err != engine.ErrNotReplayable {
		t.Fatalf("second Replay = %v, want ErrNotReplayable", err)
	}
}
