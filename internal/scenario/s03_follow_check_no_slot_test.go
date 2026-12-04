package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// TestS03_FollowCheckNoSlot: a follow check with no profile_read slot within
// 5 s is replaced by the follow ask (design §8.4 step table).
func TestS03_FollowCheckNoSlot(t *testing.T) {
	t.Skip("needs Task 10")
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{})
	w.exec(`UPDATE rate_buckets SET next_slot = $2 WHERE ig_account_id = $1 AND limit_kind = 'profile_read'`,
		acct, w.Clock.Now().Add(10*time.Second))
	w.Comment(acct, media, "ann", "link")
	w.RunFor(time.Minute)
	run := w.RunOf(wf, "ann")
	if run.Step != model.StepFollowAsk {
		t.Fatalf("step = %s, want follow_ask", run.Step)
	}
	for _, c := range w.Meta.Calls() {
		if c.Kind == metafake.KindFollowCheck {
			t.Fatalf("unexpected follow_check call: %+v", c)
		}
	}
}
