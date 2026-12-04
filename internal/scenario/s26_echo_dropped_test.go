package scenario

import (
	"testing"
	"time"
)

// TestS26_EchoDropped: an is_echo message (our own DM coming back) containing
// the keyword is dropped: not deduped, not routed, window untouched.
func TestS26_EchoDropped(t *testing.T) {
	w := New(t)
	acct := w.Account("creator")
	until := w.Clock.Now().Add(5 * time.Hour)
	w.exec(`INSERT INTO contacts (ig_account_id, ig_user_id, window_until) VALUES ($1, 'ann', $2)`, acct, until)

	w.Echo(acct, "ann", "LINK")

	var n int
	if err := w.Pool.QueryRow(w.Ctx, `SELECT count(*) FROM message_dedup`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("message_dedup rows = %d (err %v), want 0", n, err)
	}
	if err := w.Pool.QueryRow(w.Ctx, `SELECT count(*) FROM river_job`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("jobs = %d (err %v), want 0", n, err)
	}
	var got time.Time
	if err := w.Pool.QueryRow(w.Ctx, `SELECT window_until FROM contacts WHERE ig_user_id = 'ann'`).Scan(&got); err != nil || !got.Equal(until) {
		t.Fatalf("window_until = %v (err %v), want %v", got, err, until)
	}
}
