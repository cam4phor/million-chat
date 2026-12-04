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
// 1–6); the seventh failure fails the run with code 1. The cap counts this
// step's retries (R46), so a run restarted at a later attempt gets 6 too.
func TestS35_RetryCap(t *testing.T) {
	t.Run("first attempt", testRetryCapFirstAttempt)
	t.Run("restarted run", testRetryCapRestarted)
}

func testRetryCapFirstAttempt(t *testing.T) {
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

// testRetryCapRestarted: the run already had two greeting retries (attempts 1
// and 2) and expired at attempt 3; a new comment restarts it (T2) at attempt
// 4. Its greeting is still retried 6 times (attempts 4–9), then fails at 10.
func testRetryCapRestarted(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{})
	w.Comment(acct, media, "ann", "link")
	run := w.RunOf(wf, "ann")
	for attempt := 1; attempt <= 2; attempt++ {
		w.exec(`INSERT INTO run_steps (run_id, step, attempt, state, meta_error_code, done_at)
			VALUES ($1, 'greeting', $2, 'failed', 1, $3)`, run.ID, attempt, w.Clock.Now())
		w.exec(`INSERT INTO run_events (run_id, step, attempt, kind, code, at)
			VALUES ($1, 'greeting', $2, 'retry', 1, $3)`, run.ID, attempt, w.Clock.Now())
	}
	w.exec(`UPDATE runs SET state = 'Expired', expired_by = 'deadline', attempt = 3 WHERE id = $1`, run.ID)

	w.Clock.Advance(time.Hour)
	second := w.Comment(acct, media, "ann", "link")
	if r := w.RunOf(wf, "ann"); w.Outcome(second) != "matched" || r.Attempt != 4 || r.State != model.StateQueued {
		t.Fatalf("run = %+v, outcome %q; want restarted at attempt 4", r, w.Outcome(second))
	}
	codeOne := &meta.GraphError{HTTPStatus: 500, Code: 1, Message: "An unknown error occurred"}
	w.Meta.Script(metafake.KindPrivateReply, "ann", codeOne, codeOne, codeOne, codeOne, codeOne, codeOne, codeOne)
	// Backoff stays per run attempt (R25c): 240+480+600×4 s = 52 min.
	w.RunFor(60 * time.Minute)

	run = w.RunOf(wf, "ann")
	if run.State != model.StateFailed || run.Step != model.StepGreeting || run.Attempt != 10 {
		t.Fatalf("run = %+v, want Failed on greeting at attempt 10", run)
	}
	if n := len(w.Meta.Calls()); n != 7 {
		t.Fatalf("calls = %d, want 7", n)
	}
	var retries []int
	for _, e := range w.Events(run.ID) {
		if e.Kind == "retry" && e.Attempt >= 4 {
			retries = append(retries, e.Attempt)
		}
	}
	if len(retries) != 6 || retries[0] != 4 || retries[5] != 9 {
		t.Fatalf("retry events after the restart at attempts %v, want 4..9", retries)
	}
	l := w.Ledger(run.ID)
	if last := l[len(l)-1]; last.Step != model.StepGreeting || last.Attempt != 10 || last.State != "failed" || last.Code != 1 {
		t.Fatalf("ledger = %+v, want greeting failed (1) at attempt 10", l)
	}
}
