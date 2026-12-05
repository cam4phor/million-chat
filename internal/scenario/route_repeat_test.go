package scenario

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/riverqueue/river"

	"github.com/million-chat/mc/internal/ingest"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/router"
)

// replayRoute runs the route job of an already-routed comment once more, as
// River does when it retries a job whose transaction committed.
func (w *World) replayRoute(acct int64, commentID string) {
	w.T.Helper()
	var payload json.RawMessage
	if err := w.Pool.QueryRow(w.Ctx, `SELECT payload FROM comments WHERE comment_id = $1`, commentID).Scan(&payload); err != nil {
		w.T.Fatal(err)
	}
	job := &river.Job[ingest.RouteArgs]{Args: ingest.RouteArgs{
		Source: "comment", CommentID: commentID, AccountID: w.igUserID(acct), Entry: payload}}
	if err := router.NewRouteWorker(w.Pool, w.Clock, w.River).Work(w.Ctx, job); err != nil {
		w.T.Fatalf("replay route %s: %v", commentID, err)
	}
}

// R43: a replayed route job for an old comment, after a newer comment moved
// the run (repeat_moved), changes nothing.
func TestRoute_ReplayAfterMoveIsNoOp(t *testing.T) {
	w, acct, wf, media, first := repeatSetup(t)
	w.Clock.Advance(10 * time.Minute)
	second := w.Comment(acct, media, "ann", "LINK")
	if got := w.Outcome(second); got != "repeat_moved" {
		t.Fatalf("outcome = %q, want repeat_moved", got)
	}
	before := w.RunOf(wf, "ann")

	w.replayRoute(acct, first)
	after := w.RunOf(wf, "ann")
	if after.CommentID == nil || *after.CommentID != second || after.Attempt != before.Attempt ||
		after.State != before.State || !after.CreatedAt.Equal(before.CreatedAt) {
		t.Fatalf("replay changed the run: comment_id %s -> %v, attempt %d -> %d, state %s -> %s (first %s, second %s)",
			*before.CommentID, ptr(after.CommentID), before.Attempt, after.Attempt, before.State, after.State, first, second)
	}
	if got := w.Outcome(first); got != "matched" {
		t.Fatalf("first outcome = %q, want matched (unchanged)", got)
	}
}

// A greeting in line on the Send API (window open) is not a private-reply
// greeting: a second comment is a plain repeat and the run keeps its comment.
func TestRoute_RepeatWhileSendAPIGreetingQueued(t *testing.T) {
	w, acct, wf, media, first := repeatSetup(t)
	run := w.RunOf(wf, "ann")
	w.exec(`UPDATE runs SET limit_kind = 'send_api' WHERE id = $1`, run.ID)
	second := w.Comment(acct, media, "ann", "LINK")
	if got := w.Outcome(second); got != "repeat" {
		t.Fatalf("outcome = %q, want repeat", got)
	}
	if after := w.RunOf(wf, "ann"); *after.CommentID != first || after.Attempt != 1 || after.State != model.StateQueued {
		t.Fatalf("run = %+v, want unchanged on %s", after, first)
	}
}

// A run Held on the private-reply greeting (workflow paused) moves to the new
// comment like a Queued one: repeat_moved, place kept.
func TestRoute_RepeatWhileHeldMoves(t *testing.T) {
	w := New(t)
	acct := w.Account("creator")
	wf, media := w.Reel(acct, ReelOpts{Paused: true})
	w.Comment(acct, media, "ann", "link")
	before := w.RunOf(wf, "ann")
	if before.State != model.StateHeld {
		t.Fatalf("state = %s, want Held", before.State)
	}
	w.Clock.Advance(10 * time.Minute)
	second := w.Comment(acct, media, "ann", "link")
	if got := w.Outcome(second); got != "repeat_moved" {
		t.Fatalf("outcome = %q, want repeat_moved", got)
	}
	after := w.RunOf(wf, "ann")
	if *after.CommentID != second || after.State != model.StateHeld || after.Attempt != 1 ||
		!after.CreatedAt.Equal(before.CreatedAt) || !after.DueAt.Equal(before.DueAt) {
		t.Fatalf("run = %+v, want Held on %s, place kept (before %+v)", after, second, before)
	}
}

func ptr(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

// R45: a run restarted by a new comment after it Failed or Expired starts its
// greeting afresh, with greeting_resent false (one re-send per attempt cycle).
func TestRoute_RestartResetsGreetingResent(t *testing.T) {
	for _, state := range []string{"Failed", "Expired"} {
		t.Run(state, func(t *testing.T) {
			w, acct, wf, media, _ := repeatSetup(t)
			run := w.RunOf(wf, "ann")
			w.exec(`UPDATE runs SET state = $2, expired_by = CASE WHEN $2 = 'Expired' THEN 'deadline' ELSE '' END,
				greeting_resent = true WHERE id = $1`, run.ID, state)
			w.Clock.Advance(time.Hour)
			second := w.Comment(acct, media, "ann", "LINK")
			after := w.RunOf(wf, "ann")
			if *after.CommentID != second || after.Attempt != 2 || after.State != model.StateQueued || after.GreetingResent {
				t.Fatalf("run = %+v, want restarted on %s with greeting_resent false", after, second)
			}
		})
	}
}

// R45: on a greeting-only workflow nothing follows the greeting, so a DM
// keyword before any comment starts no run; the person's later comment still
// gets the greeting (by the Send API: the DM opened the window).
func TestDM_GreetingOnlyWorkflowStartsNoRun(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{DMKeyword: "LINK",
		Steps: []model.StepSpec{{Kind: "greeting", Config: json.RawMessage(`{"text":"hi"}`)}}})
	w.DM(acct, "ann", "LINK")
	if n := w.RunCount(); n != 0 {
		t.Fatalf("runs after the DM = %d, want 0", n)
	}
	c := w.Comment(acct, media, "ann", "link")
	if got := w.Outcome(c); got != "matched" {
		t.Fatalf("comment outcome = %q, want matched", got)
	}
	w.RunFor(time.Minute)
	calls := w.Meta.Calls()
	if len(calls) != 1 || calls[0].Kind != metafake.KindSendDM || calls[0].IGUserID != "ann" || calls[0].Text != "hi" {
		t.Fatalf("calls = %+v, want one greeting to ann", calls)
	}
	if run := w.RunOf(wf, "ann"); run.Origin != "comment" || run.Step != model.StepGreeting {
		t.Fatalf("run = %+v, want the comment's run on the greeting", run)
	}
}
