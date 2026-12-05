package scenario

import (
	"fmt"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// TestS04_PublicReplyFull: no comment_reply slot within 60 s no longer skips
// the public reply (review item 2, 6 Dec 2026). The run moves to the greeting
// at once and the reply waits in the side queue until a slot is free.
func TestS04_PublicReplyFull(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{Steps: []model.StepSpec{{Kind: "public_reply"}, {Kind: "greeting"}}})
	w.exec(`UPDATE rate_buckets SET next_slot = $2 WHERE ig_account_id = $1 AND limit_kind = 'comment_reply'`,
		acct, w.Clock.Now().Add(2*time.Minute))
	w.Comment(acct, media, "ann", "link")
	if run := w.RunOf(wf, "ann"); run.Step != model.StepGreeting {
		t.Fatalf("step = %s, want greeting", run.Step)
	}
	if n := len(w.callsOf(metafake.KindPublicReply)); n != 0 {
		t.Fatalf("public replies before the slot = %d, want 0", n)
	}

	w.RunFor(3 * time.Minute)
	if n := len(w.callsOf(metafake.KindPublicReply)); n != 1 {
		t.Fatalf("public replies = %d, want 1", n)
	}
	var reply string
	for _, l := range w.Ledger(w.RunOf(wf, "ann").ID) {
		if l.Step == model.StepPublicReply {
			reply = l.State
		}
	}
	if reply != "sent" {
		t.Fatalf("public_reply ledger = %q, want sent", reply)
	}
}

// TestS04b_PublicReplyBurst: ten comments at once on a 120/h reply bucket.
// Every commenter gets the public reply, and no first DM waits for one.
func TestS04b_PublicReplyBurst(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	_, media := w.Reel(acct, ReelOpts{Steps: []model.StepSpec{{Kind: "public_reply", Config: []byte(`{"text":"check your DMs"}`)}, {Kind: "greeting"}}})
	for i := range 10 {
		w.Comment(acct, media, fmt.Sprintf("p%d", i), "link")
	}
	w.RunFor(2 * time.Minute)
	if n := len(w.callsOf(metafake.KindPrivateReply)); n < 3 {
		t.Fatalf("greetings after 2 min = %d, want the greeting bucket's pace, not the reply bucket's", n)
	}
	w.RunFor(10 * time.Minute) // 120/h: one reply every 30 s
	if n := len(w.callsOf(metafake.KindPublicReply)); n != 10 {
		t.Fatalf("public replies = %d, want 10", n)
	}
}
