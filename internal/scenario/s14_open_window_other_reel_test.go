package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// TestS14_OpenWindowOtherReel: a person who DMed 3 h ago, then comments on
// another reel, gets the greeting as a DM (Send API, window open) in the next
// tick, and no private reply.
func TestS14_OpenWindowOtherReel(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wfA, _ := w.Reel(acct, ReelOpts{DMKeyword: "LINK"})
	wfB, mediaB := w.Reel(acct, ReelOpts{})

	w.DM(acct, "ann", "hello there") // opens the window; matches no keyword
	w.Clock.Advance(3 * time.Hour)

	w.Comment(acct, mediaB, "ann", "love it")
	run := w.RunOf(wfB, "ann")
	if run.LimitKind != model.LimitSendAPI || run.State != model.StateQueued || run.Step != model.StepGreeting {
		t.Fatalf("run = %+v, want Queued greeting on send_api", run)
	}

	w.Tick()
	calls := w.Meta.Calls()
	if len(calls) != 1 || calls[0].Kind != metafake.KindSendDM || calls[0].IGUserID != "ann" {
		t.Fatalf("calls = %+v, want exactly one SendDM to ann", calls)
	}
	for _, c := range calls {
		if c.Kind == metafake.KindPrivateReply {
			t.Fatalf("private reply sent: %+v", c)
		}
	}
	if got := w.RunOf(wfB, "ann"); got.Step != model.StepFollowCheck {
		t.Fatalf("run = %+v, want on follow_check after the greeting", got)
	}
	if n := w.RunCount(); n != 1 {
		t.Fatalf("runs = %d, want 1 (none on reel A %d)", n, wfA)
	}
}
