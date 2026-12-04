package scenario

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/million-chat/mc/internal/store"
)

// TestS30_DataDeleted: Meta's data-deletion callback for a person with a
// queued run removes their contact, comments, runs and ledger (design §9.5);
// nothing more is sent.
func TestS30_DataDeleted(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	_, media := w.Reel(acct, ReelOpts{})
	w.Comment(acct, media, "ann", "link")
	w.Comment(acct, media, "bob", "link")

	if err := store.InTx(w.Ctx, w.Pool, func(tx pgx.Tx) error {
		return store.DeleteContactData(w.Ctx, tx, acct, "ann")
	}); err != nil {
		t.Fatal(err)
	}
	var contacts, comments int
	if err := w.Pool.QueryRow(w.Ctx, `SELECT (SELECT count(*) FROM contacts WHERE ig_user_id = 'ann'),
		(SELECT count(*) FROM comments c WHERE c.payload->'from'->>'id' = 'ann')`).Scan(&contacts, &comments); err != nil {
		t.Fatal(err)
	}
	if contacts != 0 || comments != 0 || w.RunCount() != 1 {
		t.Fatalf("contacts=%d comments=%d runs=%d, want 0, 0, 1 (bob's)", contacts, comments, w.RunCount())
	}

	w.Tick()
	for _, c := range w.Meta.Calls() {
		if c.IGUserID == "ann" {
			t.Fatalf("Meta call for ann after deletion: %+v", c)
		}
	}
}
