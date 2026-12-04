package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/meta/metafake"
)

// TestS27_Backfill: the app was unsubscribed for 2 h; 3 comments from the gap
// are listed by Meta, one of them already stored. One resubscribe, two new
// comments stored with Meta's commented_at, and a second check stores nothing.
func TestS27_Backfill(t *testing.T) {
	w := New(t)
	acct := w.Account("creator")
	wf, media := w.Reel(acct, ReelOpts{})
	w.Meta.SetSubscribed(acct, false)

	t1 := w.Clock.Now().Add(20 * time.Minute)
	t2 := w.Clock.Now().Add(50 * time.Minute)
	t3 := w.Clock.Now().Add(100 * time.Minute)
	stored := w.Comment(acct, media, "ann", "link") // arrived before the outage
	w.exec(`UPDATE comments SET commented_at = $2 WHERE comment_id = $1`, stored, t1)
	w.Meta.AddComment(acct, meta.Comment{ID: stored, MediaID: media, FromID: "ann", Text: "link", CommentedAt: t1})
	w.Meta.AddComment(acct, meta.Comment{ID: "gap_2", MediaID: media, FromID: "bob", Text: "link", CommentedAt: t2})
	w.Meta.AddComment(acct, meta.Comment{ID: "gap_3", MediaID: media, FromID: "cy", Text: "LINK please", CommentedAt: t3})
	w.Clock.Advance(2 * time.Hour)

	if err := w.CheckSubscriptions(); err != nil {
		t.Fatal(err)
	}
	if n := len(w.callsOf(metafake.KindSubscribe)); n != 1 {
		t.Fatalf("subscribe calls = %d, want 1", n)
	}
	var n int
	if err := w.Pool.QueryRow(w.Ctx, `SELECT count(*) FROM comments`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("comments = %d (err %v), want 3", n, err)
	}
	for id, want := range map[string]time.Time{"gap_2": t2, "gap_3": t3} {
		var got time.Time
		if err := w.Pool.QueryRow(w.Ctx, `SELECT commented_at FROM comments WHERE comment_id = $1`, id).Scan(&got); err != nil || !got.Equal(want) {
			t.Fatalf("%s commented_at = %v (err %v), want %v", id, got, err, want)
		}
		if got := w.Outcome(id); got != "matched" {
			t.Fatalf("%s outcome = %q, want matched (routed through T2)", id, got)
		}
	}
	w.RunOf(wf, "bob")
	w.RunOf(wf, "cy")
	if got := w.RunCount(); got != 3 {
		t.Fatalf("runs = %d, want 3 (ann, bob, cy)", got)
	}

	// Second check an hour later: subscribed, last_subscribed_ok is fresh.
	w.Clock.Advance(time.Hour)
	if err := w.CheckSubscriptions(); err != nil {
		t.Fatal(err)
	}
	if n := len(w.callsOf(metafake.KindSubscribe)); n != 1 {
		t.Fatalf("subscribe calls after second check = %d, want 1", n)
	}
	if n := len(w.callsOf(metafake.KindListComments)); n != 1 {
		t.Fatalf("list_comments calls after second check = %d, want 1 (one media, one backfill)", n)
	}
}

func (w *World) callsOf(k metafake.CallKind) []metafake.Call {
	var out []metafake.Call
	for _, c := range w.Meta.Calls() {
		if c.Kind == k {
			out = append(out, c)
		}
	}
	return out
}
