package store_test

import (
	"strings"
	"testing"

	"github.com/million-chat/mc/internal/store/storetest"
)

// The retention job's foreign-key checks and age scans need these (0007).
func TestRetentionIndexesExist(t *testing.T) {
	pool := storetest.MigratedDB(t)
	for _, name := range []string{
		"runs_comment_idx", "runs_contact_idx", "runs_ended_created_idx",
		"contacts_idle_idx", "login_failures_at_idx", "comments_contact_idx", "comments_received_idx", "message_dedup_seen_idx",
		"dead_letters_received_idx", "run_events_at_idx", "sessions_last_seen_idx", "oauth_states_created_idx",
	} {
		var n int
		if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM pg_indexes WHERE schemaname = 'public' AND indexname = $1`, name).Scan(&n); err != nil || n != 1 {
			t.Errorf("index %s: count %d, err %v", name, n, err)
		}
	}
	var def string
	if err := pool.QueryRow(t.Context(), `SELECT indexdef FROM pg_indexes WHERE indexname = 'runs_ended_created_idx'`).Scan(&def); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"created_at", "Done", "Failed", "Expired"} {
		if !strings.Contains(def, want) {
			t.Errorf("runs_ended_created_idx = %s, missing %s", def, want)
		}
	}
}
