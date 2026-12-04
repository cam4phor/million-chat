package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// TestS35_RetryCap: a private-reply greeting that gets code 1 seven times in
// a row is retried six times (one run_events row of kind retry per attempt
// 1–6); the seventh failure fails the run with code 1.
func TestS35_RetryCap(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{})
	codeOne := &meta.GraphError{HTTPStatus: 500, Code: 1, Message: "An unknown error occurred"}
	w.Meta.Script(metafake.KindPrivateReply, "ann", codeOne, codeOne, codeOne, codeOne, codeOne, codeOne, codeOne)
	w.Comment(acct, media, "ann", "link")

	// Backoff 30 s × 2^(attempt−1), capped at 10 min: 30+60+120+240+480+600 s.
	w.RunFor(30 * time.Minute)

	run := w.RunOf(wf, "ann")
	if run.State != model.StateFailed || run.Step != model.StepGreeting || run.Attempt != 7 {
		t.Fatalf("run = %+v, want Failed on greeting at attempt 7", run)
	}
	if n := len(w.Meta.Calls()); n != 7 {
		t.Fatalf("calls = %d, want 7", n)
	}
	l := w.Ledger(run.ID)
	if len(l) != 7 {
		t.Fatalf("ledger = %+v, want 7 greeting rows", l)
	}
	for i, s := range l {
		if s.Step != model.StepGreeting || s.Attempt != i+1 || s.State != "failed" || s.Code != 1 {
			t.Fatalf("ledger[%d] = %+v, want greeting failed (1) at attempt %d", i, s, i+1)
		}
	}
	ev := w.Events(run.ID)
	if len(ev) != 6 {
		t.Fatalf("events = %+v, want 6 retries", ev)
	}
	for i, e := range ev {
		if e.Kind != "retry" || e.Step != model.StepGreeting || e.Attempt != i+1 || e.Code != 1 {
			t.Fatalf("events[%d] = %+v, want retry (1) at attempt %d", i, e, i+1)
		}
	}
}
