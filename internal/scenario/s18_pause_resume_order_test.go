package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// TestS18_PauseResumeOrder: 3 runs Queued, the workflow is paused, 2 more
// comments arrive: all 5 wait in Held. Resume keeps arrival order.
func TestS18_PauseResumeOrder(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{})
	users := []string{"u1", "u2", "u3", "u4", "u5"}
	var comments []string
	comment := func(user string) {
		comments = append(comments, w.Comment(acct, media, user, "link"))
		w.Clock.Advance(time.Second)
	}
	for _, u := range users[:3] {
		comment(u)
	}
	for _, u := range users[:3] {
		if r := w.RunOf(wf, u); r.State != model.StateQueued {
			t.Fatalf("%s = %+v, want Queued", u, r)
		}
	}

	if err := engine.Pause(w.Ctx, w.Pool, w.Clock, wf); err != nil {
		t.Fatal(err)
	}
	for _, u := range users[3:] {
		comment(u)
	}
	// Make arrival order differ from id order: u5 arrived first, u1 last.
	// A release sorted by id would then be wrong.
	for i, u := range users {
		at := w.Clock.Now().Add(-time.Duration(i+1) * time.Minute)
		w.exec(`UPDATE runs SET created_at = $2, due_at = $2 WHERE id = $1`, w.RunOf(wf, u).ID, at)
	}
	created := map[string]time.Time{}
	due := map[string]time.Time{}
	for _, u := range users {
		r := w.RunOf(wf, u)
		if r.State != model.StateHeld {
			t.Fatalf("%s = %+v, want Held", u, r)
		}
		created[u], due[u] = r.CreatedAt, r.DueAt
	}
	w.RunFor(time.Minute)
	if got := w.Meta.Calls(); len(got) != 0 {
		t.Fatalf("calls while paused = %+v, want none", got)
	}

	if err := engine.Resume(w.Ctx, w.Pool, w.Clock, wf); err != nil {
		t.Fatal(err)
	}
	for _, u := range users {
		r := w.RunOf(wf, u)
		if r.State != model.StateQueued || !r.CreatedAt.Equal(created[u]) || !r.DueAt.Equal(due[u]) {
			t.Fatalf("%s after resume = %+v, want Queued with created_at %v and due_at %v", u, r, created[u], due[u])
		}
	}
	w.RunFor(3 * time.Minute)
	var sent []string
	for _, c := range w.Meta.Calls() {
		if c.Kind == metafake.KindPrivateReply {
			sent = append(sent, c.CommentID)
		}
	}
	if len(sent) != len(comments) {
		t.Fatalf("greetings sent = %v, want one per comment %v", sent, comments)
	}
	for i := range comments {
		if want := comments[len(comments)-1-i]; sent[i] != want { // arrival order is the reverse of ids
			t.Fatalf("greeting order = %v, want arrival order (reverse of %v)", sent, comments)
		}
	}
}
