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

func TestValidateDraft_StepOptions(t *testing.T) {
	greet := model.StepSpec{Kind: "greeting", Config: json.RawMessage(`{"text":"Hi","button_title":"Go"}`)}
	link := func(cfg string) model.StepSpec { return model.StepSpec{Kind: "link", Config: json.RawMessage(cfg)} }
	gate := func(cfg string) model.StepSpec { return model.StepSpec{Kind: "follow_gate", Config: json.RawMessage(cfg)} }
	ok := []model.StepSpec{greet, gate(`{"ask_text":"a","done_title":"d","max_asks":3,"retries":2}`),
		link(`{"text":"x","url":"https://a.test","retries":5}`)}
	if ps := validateDraft(ok, nil, ""); len(ps) != 0 {
		t.Fatalf("problems = %+v", ps)
	}
	bad := []model.StepSpec{greet, gate(`{"ask_text":"a","done_title":"d","max_asks":6}`),
		link(`{"text":"x","url":"https://a.test","retries":-1}`)}
	ps := validateDraft(bad, nil, "")
	want := []StepProblem{{"follow_gate", "times to ask is 1 to 5"}, {"link", "retries is 0 to 5"}}
	if len(ps) != 2 || ps[0] != want[0] || ps[1] != want[1] {
		t.Fatalf("problems = %+v", ps)
	}
}

func TestConfigFor_StepOptionsRoundTrip(t *testing.T) {
	in := slotView{Kind: "follow_gate", AskText: "a", DoneTitle: "d", MaxAsks: 3, Retries: 2}
	out := slotsFrom([]model.StepSpec{{Kind: "follow_gate", Config: configFor(in)}})[0]
	if out.MaxAsks != 3 || out.Retries != 2 {
		t.Fatalf("slot = %+v", out)
	}
	// Defaults stay out of the stored config.
	if got := string(configFor(slotView{Kind: "link", Text: "x", URL: "https://a.test", MaxAsks: 1})); got != `{"text":"x","url":"https://a.test"}` {
		t.Fatalf("config = %s", got)
	}
	if s := slotsFrom(nil)[0]; s.MaxAsks != 1 || s.Retries != 0 {
		t.Fatalf("empty slot = %+v", s)
	}
}
