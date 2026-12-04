package router

import "testing"

func TestMatchKeyword(t *testing.T) {
	cases := []struct {
		text string
		kw   []string
		want bool
	}{
		{"LINK!", []string{"link"}, true},
		{"link 🔥", []string{"link"}, true},
		{"Link\n", []string{"link"}, true},
		{"pls send link", []string{"link"}, true},
		{"linked", []string{"link"}, false},
		{"blink", []string{"link"}, false},
		{"LİNK", []string{"link"}, false}, // no Turkish case folding
		{"anything at all", nil, true},    // empty list = any comment
		{"", []string{}, true},
		{"nothing here", []string{"link", "guide"}, false},
		{"send the GUIDE", []string{"link", "guide"}, true},
	}
	for _, c := range cases {
		if got := MatchKeyword(c.text, c.kw); got != c.want {
			t.Errorf("MatchKeyword(%q, %v) = %v, want %v", c.text, c.kw, got, c.want)
		}
	}
}
