package scenario

import (
	"errors"
	"testing"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/model"
)

// TestS41_ResetWhileCalling: "reset test commenter" while the greeting call
// is in Calling is refused and changes nothing; the call finishes and is
// recorded. A reset after that deletes the run, keeps the contact and the
// comment's outcome, and the next comment starts a fresh run.
func TestS41_ResetWhileCalling(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{})
	first := w.Comment(acct, media, "ann", "link")
	run := w.RunOf(wf, "ann")
	var ws int64
	if err := w.Pool.QueryRow(w.Ctx, `SELECT workspace_id FROM ig_accounts WHERE id = $1`, acct).Scan(&ws); err != nil {
		t.Fatal(err)
	}
	finish := w.StartStep(run.ID)

	if err := engine.ResetContact(w.Ctx, w.Pool, ws, wf, run.ContactID); !errors.Is(err, engine.ErrCallInProgress) {
		t.Fatalf("reset during the call = %v, want ErrCallInProgress", err)
	}
	finish()
	if got := w.RunOf(wf, "ann"); got.State != model.StateWaiting {
		t.Fatalf("run = %+v, want Waiting (the call was recorded)", got)
	}

	if err := engine.ResetContact(w.Ctx, w.Pool, ws, wf, run.ContactID); err != nil {
		t.Fatal(err)
	}
	if n := w.RunCount(); n != 0 {
		t.Fatalf("runs = %d, want 0", n)
	}
	if o := w.Outcome(first); o != "matched" {
		t.Fatalf("first comment outcome = %q, want matched (kept)", o)
	}

	second := w.Comment(acct, media, "ann", "link again")
	fresh := w.RunOf(wf, "ann")
	if fresh.ID == run.ID || fresh.ContactID != run.ContactID || fresh.Attempt != 1 ||
		fresh.State != model.StateQueued || fresh.Step != model.StepGreeting || w.Outcome(second) != "matched" {
		t.Fatalf("new run = %+v (outcome %q), want a fresh Queued greeting run for the same contact", fresh, w.Outcome(second))
	}
	if l := w.Ledger(fresh.ID); len(l) != 0 {
		t.Fatalf("ledger of the fresh run = %+v, want empty", l)
	}
}
