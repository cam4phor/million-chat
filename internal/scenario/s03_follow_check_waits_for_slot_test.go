package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// TestS03_FollowCheckWaitsForSlot: a follow check whose profile_read slot is
// a while away waits for it; a busy bucket never counts as "not following"
// (review item 1, 6 Dec 2026). A follower then gets the link, not the ask.
func TestS03_FollowCheckWaitsForSlot(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{})
	w.Comment(acct, media, "ann", "link")
	w.RunFor(time.Minute) // greeting sent, waiting for the tap
	// The next profile_read slot is 2 minutes away when the tap enters the follow check.
	w.exec(`UPDATE rate_buckets SET next_slot = $2 WHERE ig_account_id = $1 AND limit_kind = 'profile_read'`,
		acct, w.Clock.Now().Add(2*time.Minute))
	w.Tap(acct, "ann", w.Payload(w.RunOf(wf, "ann").ID, model.StepGreeting))
	w.RunFor(30 * time.Second)
	if run := w.RunOf(wf, "ann"); run.Step != model.StepFollowCheck || run.State != model.StateQueued {
		t.Fatalf("run = %+v, want Queued on follow_check", run)
	}

	w.RunFor(3 * time.Minute)
	if run := w.RunOf(wf, "ann"); run.State != model.StateDone {
		t.Fatalf("run = %+v, want Done", run)
	}
	want := []metafake.CallKind{metafake.KindPrivateReply, metafake.KindFollowCheck, metafake.KindSendDM}
	if got := w.callKinds(); !sameKinds(got, want) {
		t.Fatalf("calls = %v, want %v (greeting, check, link)", got, want)
	}
}
