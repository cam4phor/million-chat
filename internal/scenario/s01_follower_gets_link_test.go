package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// callKinds lists the kinds of the fake Meta's calls, in order.
func (w *World) callKinds() []metafake.CallKind {
	var out []metafake.CallKind
	for _, c := range w.Meta.Calls() {
		out = append(out, c.Kind)
	}
	return out
}

func sameKinds(a, b []metafake.CallKind) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestS01_FollowerGetsLink: comment → greeting → tap → follow check says
// follows → link; Done, one greeting, one link.
func TestS01_FollowerGetsLink(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{})
	w.Comment(acct, media, "ann", "link")
	w.RunFor(time.Minute)
	run := w.RunOf(wf, "ann")
	if run.State != model.StateWaiting || run.Step != model.StepGreeting {
		t.Fatalf("after greeting: %+v, want Waiting on greeting", run)
	}

	w.Tap(acct, "ann", w.Payload(run.ID, model.StepGreeting))
	w.RunFor(time.Minute)
	if got := w.RunOf(wf, "ann"); got.State != model.StateDone {
		t.Fatalf("run = %+v, want Done", got)
	}
	want := []metafake.CallKind{metafake.KindPrivateReply, metafake.KindFollowCheck, metafake.KindSendDM}
	if got := w.callKinds(); !sameKinds(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	if c := w.Meta.Calls()[2]; c.IGUserID != "ann" || len(c.Buttons) != 0 {
		t.Fatalf("link call = %+v", c)
	}
}
