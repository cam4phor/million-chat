package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/model"
)

// TestS21_PausePastDeadline: a greeting Held while its workflow is paused is
// Expired by the sweeper once commented_at + 6.5 days has passed.
func TestS21_PausePastDeadline(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{Paused: true})
	w.Comment(acct, media, "ann", "link")
	if r := w.RunOf(wf, "ann"); r.State != model.StateHeld {
		t.Fatalf("run = %+v, want Held", r)
	}

	w.Clock.Advance(6 * 24 * time.Hour)
	w.sweep()
	if r := w.RunOf(wf, "ann"); r.State != model.StateHeld {
		t.Fatalf("after 6 days: %+v, want still Held", r)
	}

	w.Clock.Advance(24 * time.Hour) // 7 days: past 6.5
	w.sweep()
	r := w.RunOf(wf, "ann")
	if r.State != model.StateExpired || r.ExpiredBy != "deadline" {
		t.Fatalf("after 7 days: %+v, want Expired by deadline", r)
	}
	if got := w.Meta.Calls(); len(got) != 0 {
		t.Fatalf("calls = %+v, want none", got)
	}
}
