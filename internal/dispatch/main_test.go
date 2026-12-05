package dispatch_test

import (
	"os"
	"testing"

	"github.com/million-chat/mc/internal/store"
)

// TestMain keeps the 200/h greeting bucket the pacing and ramp tests were
// written for; the shipped start rate is checked in internal/limits.
func TestMain(m *testing.M) {
	store.Rates.PrivateReplyStart = 200
	os.Exit(m.Run())
}
