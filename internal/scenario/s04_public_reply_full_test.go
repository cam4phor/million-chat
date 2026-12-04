package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/model"
)

// TestS04_PublicReplyFull: no comment_reply slot within 60 s skips the public
// reply and the run moves to the greeting.
func TestS04_PublicReplyFull(t *testing.T) {
	t.Skip("needs Task 10")
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{Steps: []model.StepSpec{{Kind: "public_reply"}, {Kind: "greeting"}}})
	w.exec(`UPDATE rate_buckets SET next_slot = $2 WHERE ig_account_id = $1 AND limit_kind = 'comment_reply'`,
		acct, w.Clock.Now().Add(2*time.Minute))
	w.Comment(acct, media, "ann", "link")
	run := w.RunOf(wf, "ann")
	ledger := w.Ledger(run.ID)
	if len(ledger) != 1 || ledger[0].Step != model.StepPublicReply || ledger[0].State != "skipped" {
		t.Fatalf("ledger = %+v, want public_reply skipped", ledger)
	}
	if run.Step != model.StepGreeting {
		t.Fatalf("step = %s, want greeting", run.Step)
	}
}
