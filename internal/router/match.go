package router

import (
	"strings"
	"unicode"
)

// MatchKeyword reports whether text contains one of keywords as a whole word,
// ignoring case. Words are runs of letters and digits, so "LINK!" and
// "link 🔥" match "link" while "linked" and "blink" do not. Case folding is
// Unicode simple folding, not Turkish: "LİNK" does not match "link". An empty
// keyword list matches any comment.
func MatchKeyword(text string, keywords []string) bool {
	if len(keywords) == 0 {
		return true
	}
	words := strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	for _, k := range keywords {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		for _, w := range words {
			if strings.EqualFold(w, k) {
				return true
			}
		}
	}
	return false
}
