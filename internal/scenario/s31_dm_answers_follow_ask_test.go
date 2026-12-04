package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// TestS31_DMAnswersFollowAsk: a DM "LINK" while waiting on the follow ask
// counts as its answer: the link goes next.
func TestS31_DMAnswersFollowAsk(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{DMKeyword: "LINK", Steps: ContinueSteps()})
	w.Meta.SetFollows("ann", false)
	w.Comment(acct, media, "ann", "link")
	w.RunFor(time.Minute)
	run := w.RunOf(wf, "ann")
	w.Tap(acct, "ann", w.Payload(run.ID, model.StepGreeting))
	w.RunFor(time.Minute)
	if got := w.RunOf(wf, "ann"); got.State != model.StateWaiting || got.Step != model.StepFollowAsk {
		t.Fatalf("run = %+v, want Waiting on follow_ask", got)
	}

	w.DM(acct, "ann", "ok LINK please")
	after := w.RunOf(wf, "ann")
	if after.State != model.StateQueued || after.Step != model.StepLink {
		t.Fatalf("run = %+v, want Queued on link", after)
	}
	if w.RunCount() != 1 {
		t.Fatalf("runs = %d, want 1", w.RunCount())
	}

	t.Run("link sent", func(t *testing.T) {
		w.RunFor(time.Minute)
		if got := w.RunOf(wf, "ann"); got.State != model.StateDone {
			t.Fatalf("run = %+v, want Done", got)
		}
		want := []metafake.CallKind{metafake.KindPrivateReply, metafake.KindFollowCheck, metafake.KindSendDM, metafake.KindSendDM}
		if got := w.callKinds(); !sameKinds(got, want) {
			t.Fatalf("calls = %v, want %v (greeting, check, ask, link)", got, want)
		}
		if l := w.Meta.Calls()[3]; l.IGUserID != "ann" || len(l.Buttons) != 0 {
			t.Fatalf("link call = %+v", l)
		}
	})
}
