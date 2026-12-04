package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/model"
)

// TestS09_OldButton: an old greeting button cannot skip a queued link or
// answer the follow ask.
func TestS09_OldButton(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{Steps: ContinueSteps()})
	w.Comment(acct, media, "ann", "link")
	run := w.RunOf(wf, "ann")
	w.sentWaiting(run.ID, model.StepGreeting)
	w.Tap(acct, "ann", w.Payload(run.ID, model.StepGreeting))

	// The follow check said no; the follow ask was sent (Task 9 does this).
	w.exec(`UPDATE runs SET step = 'follow_ask' WHERE id = $1`, run.ID)
	w.sentWaiting(run.ID, model.StepFollowAsk)
	w.Clock.Advance(time.Hour)

	before := w.RunOf(wf, "ann")
	w.Tap(acct, "ann", w.Payload(run.ID, model.StepGreeting))
	sameRun(t, before, w.RunOf(wf, "ann"))

	w.Tap(acct, "ann", w.Payload(run.ID, model.StepFollowAsk))
	onLink := w.RunOf(wf, "ann")
	if onLink.State != model.StateQueued || onLink.Step != model.StepLink {
		t.Fatalf("after follow_ask tap: %+v, want Queued on link", onLink)
	}
	w.Tap(acct, "ann", w.Payload(run.ID, model.StepGreeting))
	w.Tap(acct, "ann", w.Payload(run.ID, model.StepFollowAsk))
	sameRun(t, onLink, w.RunOf(wf, "ann"))
	if calls := w.Meta.Calls(); len(calls) != 0 {
		t.Fatalf("Meta calls = %+v, want none", calls)
	}
}
