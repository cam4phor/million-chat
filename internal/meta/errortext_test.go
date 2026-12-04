package meta_test

import (
	"testing"

	"github.com/million-chat/mc/internal/meta"
)

// TestErrorText: every row of design §8.7 in plain words.
func TestErrorText(t *testing.T) {
	for _, c := range []struct {
		code, subcode int
		want          string
	}{
		{4, 0, "Instagram rate limit"},
		{17, 0, "Instagram rate limit"},
		{32, 0, "Instagram rate limit"},
		{613, 0, "Instagram rate limit"},
		{80002, 0, "Instagram rate limit"},
		{-1, 0, "already replied to this comment"},
		{100, 2534001, "person unavailable"},
		{100, 2534014, "person unavailable"},
		{100, 33, "Instagram error 100"},
		{368, 0, "account temporarily blocked by Instagram"},
		{190, 0, "access token expired — reconnect the account"},
		{10, 0, "permission missing"},
		{200, 0, "permission missing"},
		{230, 0, "permission missing"},
		{551, 0, "person unavailable"},
		{1, 0, "Instagram did not answer"},
		{2, 0, "Instagram did not answer"},
		{0, 0, "Instagram did not answer"}, // HTTP 5xx or timeout: no Graph code
		{9007, 0, "Instagram error 9007"},
	} {
		if got := meta.ErrorText(c.code, c.subcode); got != c.want {
			t.Errorf("ErrorText(%d, %d) = %q, want %q", c.code, c.subcode, got, c.want)
		}
	}
}
