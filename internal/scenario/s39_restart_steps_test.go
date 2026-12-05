package scenario

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/million-chat/mc/internal/model"
)

// TestRestartRefreshesSteps_DMKeyword (R60, advance row 4): a Failed run that
// a DM keyword starts again takes the workflow's current live steps; a run
// still in progress keeps its own copy.
func TestRestartRefreshesSteps_DMKeyword(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{Keywords: []string{"LINK"}, DMKeyword: "LINK"})
	w.Comment(acct, media, "ann", "LINK")
	w.Comment(acct, media, "bob", "LINK")
	w.exec(`UPDATE runs SET state = 'Failed' WHERE id = $1`, w.RunOf(wf, "ann").ID)
	bobBefore := w.RunOf(wf, "bob")

	newSteps := []model.StepSpec{
		{Kind: "greeting", Config: json.RawMessage(`{}`)},
		{Kind: "link", Config: json.RawMessage(`{"text":"New","url":"https://new.example/x"}`)},
	}
	raw, _ := json.Marshal(newSteps)
	w.exec(`UPDATE workflows SET live_steps = $2::jsonb WHERE id = $1`, wf, string(raw))

	w.DM(acct, "ann", "LINK")
	ann := w.RunOf(wf, "ann")
	if ann.State == model.StateFailed || ann.Step != model.StepLink || len(ann.Steps) != 2 ||
		!strings.Contains(string(ann.Steps[1].Config), "https://new.example/x") {
		t.Fatalf("ann = %+v, want a new attempt on the link with the current steps", ann)
	}
	if bob := w.RunOf(wf, "bob"); len(bob.Steps) != len(bobBefore.Steps) || bob.State != bobBefore.State {
		t.Fatalf("bob (in progress) = %+v, want his own copy kept %+v", bob, bobBefore)
	}
}
