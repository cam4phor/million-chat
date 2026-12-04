package web

import (
	"encoding/json"
	"testing"

	"github.com/million-chat/mc/internal/model"
)

// All four actions fit in one workflow: public reply, greeting, follow gate, link.
func TestValidateDraft_AllFourSteps(t *testing.T) {
	steps := []model.StepSpec{
		{Kind: "public_reply", Config: json.RawMessage(`{"text":"Check your DMs"}`)},
		{Kind: "greeting", Config: json.RawMessage(`{"text":"Hi","button_title":"Send it"}`)},
		{Kind: "follow_gate", Config: json.RawMessage(`{"ask_text":"Follow first","done_title":"Done"}`)},
		{Kind: "link", Config: json.RawMessage(`{"text":"Here","url":"https://shop.example"}`)},
	}
	if ps := validateDraft(steps, []string{"link"}, ""); len(ps) != 0 {
		t.Fatalf("problems = %+v", ps)
	}
	if got := len(slotsFrom(nil)); got != 4 {
		t.Fatalf("editor slots = %d, want 4", got)
	}
}
