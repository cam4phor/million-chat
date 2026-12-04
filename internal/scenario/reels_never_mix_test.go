package scenario

import (
	"testing"
	"time"
)

// TestReelsNeverMix: one person comments LINK on two reels of one account:
// two runs, each pointing at its own comment (design §8.2).
func TestReelsNeverMix(t *testing.T) {
	w := New(t)
	acct := w.Account("creator")
	wfA, mediaA := w.Reel(acct, ReelOpts{Keywords: []string{"LINK"}})
	wfB, mediaB := w.Reel(acct, ReelOpts{Keywords: []string{"LINK"}})
	cA := w.Comment(acct, mediaA, "ann", "LINK")
	cB := w.Comment(acct, mediaB, "ann", "LINK")

	if n := w.RunCount(); n != 2 {
		t.Fatalf("runs = %d, want 2", n)
	}
	a, b := w.RunOf(wfA, "ann"), w.RunOf(wfB, "ann")
	if a.CommentID == nil || *a.CommentID != cA || b.CommentID == nil || *b.CommentID != cB {
		t.Fatalf("comment ids: A %v want %s, B %v want %s", a.CommentID, cA, b.CommentID, cB)
	}
	if a.ID == b.ID {
		t.Fatal("one run for both reels")
	}

	t.Run("private replies", func(t *testing.T) {
		t.Skip("needs Task 9")
		w.RunFor(time.Minute)
	})
}
