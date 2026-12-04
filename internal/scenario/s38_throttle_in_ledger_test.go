package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// TestS38_ThrottleInLedger: two throttles on one greeting attempt each leave a
// run_events row with their code; the attempt's run_steps row is written once
// and takes the final result.
func TestS38_ThrottleInLedger(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{})
	throttle := &meta.GraphError{HTTPStatus: 400, Code: 4, Message: "Application request limit reached"}
	w.Meta.Script(metafake.KindPrivateReply, "ann", throttle, throttle)
	w.Comment(acct, media, "ann", "link")

	// Paused 90 s, then 180 s; the third call succeeds.
	w.RunFor(5 * time.Minute)

	run := w.RunOf(wf, "ann")
	if run.State != model.StateWaiting || run.Step != model.StepGreeting || run.Attempt != 1 {
		t.Fatalf("run = %+v, want Waiting on greeting at attempt 1", run)
	}
	if n := len(w.Meta.Calls()); n != 3 {
		t.Fatalf("calls = %d, want 3", n)
	}
	ev := w.Events(run.ID)
	if len(ev) != 2 {
		t.Fatalf("events = %+v, want 2 throttles", ev)
	}
	for i, e := range ev {
		if e.Kind != "throttle" || e.Step != model.StepGreeting || e.Attempt != 1 || e.Code != 4 {
			t.Fatalf("events[%d] = %+v, want throttle (4) at attempt 1", i, e)
		}
	}
	if l := w.Ledger(run.ID); len(l) != 1 || l[0].Step != model.StepGreeting || l[0].Attempt != 1 ||
		l[0].State != "sent" || l[0].Code != 0 {
		t.Fatalf("ledger = %+v, want one greeting row sent at attempt 1", l)
	}
}
