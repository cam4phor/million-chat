package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// linkQueued sets up ann's run on the link step, Queued on send_api, with a
// window that closes in one hour. DMKeyword is LINK.
func linkQueued(t *testing.T) (w *World, acct, wf, runID int64) {
	t.Helper()
	w = New(t)
	acct = w.Account("acct")
	var media string
	wf, media = w.Reel(acct, ReelOpts{DMKeyword: "LINK"})
	w.DM(acct, "ann", "hello")
	w.Comment(acct, media, "ann", "link")
	run := w.RunOf(wf, "ann")
	w.exec(`UPDATE runs SET step = 'link', limit_kind = 'send_api', due_at = $2 WHERE id = $1`, run.ID, w.Clock.Now())
	w.exec(`UPDATE contacts SET window_until = $2 WHERE id = $1`, run.ContactID, w.Clock.Now().Add(time.Hour))
	return w, acct, wf, run.ID
}

// TestS13_WindowClosesLink: a link waiting while send_api is paused expires
// when the window closes; the person's later DM "LINK" gets it.
func TestS13_WindowClosesLink(t *testing.T) {
	w, acct, wf, _ := linkQueued(t)
	// send_api is paused past the window's close, and not beyond the test.
	w.exec(`UPDATE rate_buckets SET paused_until = $2 WHERE ig_account_id = $1 AND limit_kind = 'send_api'`,
		acct, w.Clock.Now().Add(90*time.Minute))

	w.RunFor(2 * time.Hour)
	run := w.RunOf(wf, "ann")
	if run.State != model.StateExpired || run.ExpiredBy != "deadline" {
		t.Fatalf("run = %+v, want Expired by deadline", run)
	}
	if got := w.Meta.Calls(); len(got) != 0 {
		t.Fatalf("calls = %+v, want none", got)
	}

	w.DM(acct, "ann", "LINK")
	w.RunFor(time.Minute)
	if got := w.RunOf(wf, "ann"); got.State != model.StateDone {
		t.Fatalf("run = %+v, want Done", got)
	}
	want := []metafake.CallKind{metafake.KindFollowCheck, metafake.KindSendDM}
	if got := w.callKinds(); !sameKinds(got, want) {
		t.Fatalf("calls = %v, want %v (follow check, link)", got, want)
	}
}
