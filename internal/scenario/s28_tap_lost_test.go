package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/model"
)

// tapLostSetup: ann's greeting button was sent and her tap never arrived (the
// webhook outage), so the run sits Waiting.
func tapLostSetup(t *testing.T) (w *World, acct, wf int64, run model.Run) {
	t.Helper()
	w = New(t)
	acct = w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{DMKeyword: "LINK"})
	w.Comment(acct, media, "ann", "link")
	run = w.RunOf(wf, "ann")
	w.sentWaiting(run.ID, model.StepGreeting)
	w.Clock.Advance(3 * time.Hour)
	if got := w.RunOf(wf, "ann"); got.State != model.StateWaiting {
		t.Fatalf("run = %+v, want Waiting", got)
	}
	return w, acct, wf, run
}

// TestS28_TapLost: the run stays Waiting; a second tap or the DM keyword
// recovers it; otherwise it expires after 7 days.
func TestS28_TapLost(t *testing.T) {
	t.Run("second tap recovers", func(t *testing.T) {
		w, acct, wf, run := tapLostSetup(t)
		w.Tap(acct, "ann", w.Payload(run.ID, model.StepGreeting))
		got := w.RunOf(wf, "ann")
		if got.State != model.StateQueued || got.Step != model.StepFollowCheck {
			t.Fatalf("run = %+v, want Queued on follow_check", got)
		}
	})
	t.Run("DM LINK recovers", func(t *testing.T) {
		w, acct, wf, _ := tapLostSetup(t)
		w.DM(acct, "ann", "LINK")
		got := w.RunOf(wf, "ann")
		if got.State != model.StateQueued || got.Step != model.StepFollowCheck {
			t.Fatalf("run = %+v, want Queued on follow_check", got)
		}
	})
	t.Run("expires after 7 days", func(t *testing.T) {
		w, _, wf, _ := tapLostSetup(t)
		w.RunFor(time.Hour) // nothing happens while Waiting
		if got := w.RunOf(wf, "ann"); got.State != model.StateWaiting {
			t.Fatalf("run = %+v, want still Waiting", got)
		}
		// RunFor(7d) is 604,800 one-second ticks; jump the clock and sweep.
		w.Clock.Advance(7 * 24 * time.Hour)
		w.sweep()
		got := w.RunOf(wf, "ann")
		if got.State != model.StateExpired || got.ExpiredBy != "deadline" {
			t.Fatalf("run = %+v, want Expired by deadline", got)
		}
	})
}
