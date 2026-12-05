package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// TestS23_ThrottleIsolated: a throttle on account A's greeting pauses A's
// private_reply bucket and halves its rate; account B's greeting goes out in
// the same minute.
func TestS23_ThrottleIsolated(t *testing.T) {
	w := New(t)
	a, b := w.Account("acct_a"), w.Account("acct_b")
	wfA, mediaA := w.Reel(a, ReelOpts{})
	wfB, mediaB := w.Reel(b, ReelOpts{})
	w.Meta.Script(metafake.KindPrivateReply, "ann", &meta.GraphError{HTTPStatus: 400, Code: 4, Message: "Application request limit reached"})
	w.Comment(a, mediaA, "ann", "link")
	w.Comment(b, mediaB, "bob", "link")
	start := w.Clock.Now()

	w.Tick()
	var until time.Time
	var rate float64
	if err := w.Pool.QueryRow(w.Ctx, `SELECT paused_until, rate FROM rate_buckets
		WHERE ig_account_id = $1 AND limit_kind = 'private_reply'`, a).Scan(&until, &rate); err != nil {
		t.Fatal(err)
	}
	if want := start.Add(90 * time.Second); !until.Equal(want) || rate != 100 {
		t.Fatalf("A private_reply paused_until = %v, rate = %v; want %v, 100/h", until, rate, want)
	}
	if run := w.RunOf(wfA, "ann"); run.State != model.StateQueued || run.Step != model.StepGreeting {
		t.Fatalf("A run = %+v, want Queued on greeting, place kept", run)
	}

	w.RunFor(time.Minute - time.Second)
	if run := w.RunOf(wfB, "bob"); run.State != model.StateWaiting || run.Step != model.StepGreeting {
		t.Fatalf("B run = %+v, want Waiting on greeting", run)
	}
	var annCalls, bobCalls int
	for _, c := range w.Meta.Calls() {
		switch {
		case c.Kind == metafake.KindPrivateReply && c.IGUserID == "ann" && c.Acct == a:
			annCalls++
		case c.Kind == metafake.KindPrivateReply && c.IGUserID == "bob" && c.Acct == b:
			bobCalls++
		}
	}
	if annCalls != 1 || bobCalls != 1 {
		t.Fatalf("private replies: ann %d, bob %d; want 1 each (A paused for 90 s)", annCalls, bobCalls)
	}
	var paused bool
	if err := w.Pool.QueryRow(w.Ctx, `SELECT EXISTS (SELECT 1 FROM rate_buckets
		WHERE ig_account_id = $1 AND paused_until IS NOT NULL)`, b).Scan(&paused); err != nil {
		t.Fatal(err)
	}
	if paused {
		t.Fatal("account B has a pause")
	}
}
