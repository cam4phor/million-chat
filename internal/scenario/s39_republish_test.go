package scenario

import (
	"strings"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/web"
)

// TestS39_Republish: a workflow is unpublished (its runs Expire by unpublish),
// then published again through the web service (R57). The runs become Expired
// by deadline; a person who commented before comments again and the run
// restarts with a new greeting, outcome matched.
func TestS39_Republish(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{Keywords: []string{"LINK"}})
	w.Comment(acct, media, "ann", "LINK")
	before := w.RunOf(wf, "ann")

	if err := engine.Unpublish(w.Ctx, w.Pool, w.Clock, wf); err != nil {
		t.Fatal(err)
	}
	if r := w.RunOf(wf, "ann"); r.State != model.StateExpired || r.ExpiredBy != "unpublish" {
		t.Fatalf("after unpublish: %+v", r)
	}

	// Publish through the service, as the API does.
	var ws int64
	if err := w.Pool.QueryRow(w.Ctx, `SELECT workspace_id FROM ig_accounts WHERE id = $1`, acct).Scan(&ws); err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE workflows SET draft_steps = $2::jsonb WHERE id = $1`, wf,
		`[{"kind":"greeting","config":{"text":"Hi!","button_title":"Send"}},{"kind":"link","config":{"text":"Here","url":"https://shop.example/a"}}]`)
	w.Clock.Advance(time.Hour)
	if _, err := web.NewService(web.Deps{Pool: w.Pool, Clock: w.Clock}).PublishWorkflow(w.Ctx, ws, wf); err != nil {
		t.Fatal(err)
	}
	if r := w.RunOf(wf, "ann"); r.State != model.StateExpired || r.ExpiredBy != "deadline" {
		t.Fatalf("after republish: %+v, want Expired by deadline", r)
	}

	w.Clock.Advance(time.Hour)
	restartAt := w.Clock.Now()
	again := w.Comment(acct, media, "ann", "LINK")
	if got := w.Outcome(again); got != "matched" {
		t.Fatalf("outcome = %q, want matched", got)
	}
	after := w.RunOf(wf, "ann")
	if after.CommentID == nil || *after.CommentID != again || after.Attempt != before.Attempt+1 ||
		after.Step != model.StepGreeting || after.State != model.StateQueued || after.ExpiredBy != "" ||
		!after.CreatedAt.Equal(restartAt) {
		t.Fatalf("run = %+v, want restarted on the greeting", after)
	}
	// R60: the restart took the republished steps, not the run's old copy.
	if len(after.Steps) != 2 || after.Steps[1].Kind != "link" || !strings.Contains(string(after.Steps[1].Config), "https://shop.example/a") {
		t.Fatalf("restarted run steps = %+v, want the republished greeting and link", after.Steps)
	}
}
