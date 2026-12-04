package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// TestS02_NonFollowerGetsLink (gate set to continue): the follow check says no → follow ask with a
// Done button → tap → link → Done.
func TestS02_NonFollowerGetsLink(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{Steps: ContinueSteps()})
	w.Meta.SetFollows("ann", false)
	w.Comment(acct, media, "ann", "link")
	w.RunFor(time.Minute)
	run := w.RunOf(wf, "ann")
	w.Tap(acct, "ann", w.Payload(run.ID, model.StepGreeting))
	w.RunFor(time.Minute)

	asked := w.RunOf(wf, "ann")
	if asked.State != model.StateWaiting || asked.Step != model.StepFollowAsk {
		t.Fatalf("run = %+v, want Waiting on follow_ask", asked)
	}
	calls := w.Meta.Calls()
	if len(calls) != 3 || calls[2].Kind != metafake.KindSendDM || len(calls[2].Buttons) != 1 ||
		calls[2].Buttons[0].Payload != w.Payload(run.ID, model.StepFollowAsk) {
		t.Fatalf("calls = %+v, want a follow ask with a Done button", calls)
	}

	w.Tap(acct, "ann", calls[2].Buttons[0].Payload)
	w.RunFor(time.Minute)
	if got := w.RunOf(wf, "ann"); got.State != model.StateDone {
		t.Fatalf("run = %+v, want Done", got)
	}
	want := []metafake.CallKind{metafake.KindPrivateReply, metafake.KindFollowCheck, metafake.KindSendDM, metafake.KindSendDM}
	if got := w.callKinds(); !sameKinds(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	if b := w.Meta.Calls()[3].Buttons; len(b) != 0 {
		t.Fatalf("link buttons = %+v, want none", []meta.Button(b))
	}
}
