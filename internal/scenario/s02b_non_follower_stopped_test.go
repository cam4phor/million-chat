package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// TestS02b_NonFollowerStopped: with the default gate, a person who taps Done
// without following is checked again and the run stops with no link. Once they
// follow, a DM of the reel's keyword restarts the gate and the link goes out.
func TestS02b_NonFollowerStopped(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{DMKeyword: "LINK"})
	w.Meta.SetFollows("ann", false)
	w.Comment(acct, media, "ann", "link")
	w.RunFor(time.Minute)
	run := w.RunOf(wf, "ann")
	w.Tap(acct, "ann", w.Payload(run.ID, model.StepGreeting))
	w.RunFor(time.Minute)
	w.Tap(acct, "ann", w.Payload(run.ID, model.StepFollowAsk))
	w.RunFor(time.Minute)

	got := w.RunOf(wf, "ann")
	if got.State != model.StateExpired || got.ExpiredBy != "not_following" {
		t.Fatalf("run = %+v, want Expired by not_following", got)
	}
	want := []metafake.CallKind{metafake.KindPrivateReply, metafake.KindFollowCheck, metafake.KindSendDM, metafake.KindFollowCheck}
	if kinds := w.callKinds(); !sameKinds(kinds, want) {
		t.Fatalf("calls = %v, want %v (no link)", kinds, want)
	}

	w.Meta.SetFollows("ann", true)
	w.DM(acct, "ann", "LINK")
	w.RunFor(time.Minute)
	if got := w.RunOf(wf, "ann"); got.State != model.StateDone {
		t.Fatalf("after following and a DM: run = %+v, want Done", got)
	}
	want = append(want, metafake.KindFollowCheck, metafake.KindSendDM)
	if kinds := w.callKinds(); !sameKinds(kinds, want) {
		t.Fatalf("calls = %v, want %v", kinds, want)
	}
}
