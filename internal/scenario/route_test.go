package scenario

import "testing"

func TestRoute_OwnCommentIgnored(t *testing.T) {
	w := New(t)
	acct := w.Account("creator")
	_, media := w.Reel(acct, ReelOpts{})
	c := w.Comment(acct, media, "creator", "link")
	if got := w.Outcome(c); got != "own" {
		t.Fatalf("outcome = %q, want own", got)
	}
	if n := w.RunCount(); n != 0 {
		t.Fatalf("runs = %d, want 0", n)
	}
}

func TestRoute_NoWorkflow(t *testing.T) {
	w := New(t)
	acct := w.Account("creator")
	c := w.Comment(acct, "media_nobody_made", "ann", "link")
	if got := w.Outcome(c); got != "no_workflow" {
		t.Fatalf("outcome = %q, want no_workflow", got)
	}
	_, media := w.Reel(acct, ReelOpts{})
	w.exec(`UPDATE workflows SET status = 'unpublished' WHERE media_id = $1`, media)
	c = w.Comment(acct, media, "ann", "link")
	if got := w.Outcome(c); got != "no_workflow" {
		t.Fatalf("unpublished: outcome = %q, want no_workflow", got)
	}
	if n := w.RunCount(); n != 0 {
		t.Fatalf("runs = %d, want 0", n)
	}
}

func TestRoute_NoKeywordAndMatched(t *testing.T) {
	w := New(t)
	acct := w.Account("creator")
	wf, media := w.Reel(acct, ReelOpts{Keywords: []string{"LINK"}})
	c := w.Comment(acct, media, "ann", "nice reel")
	if got := w.Outcome(c); got != "no_keyword" {
		t.Fatalf("outcome = %q, want no_keyword", got)
	}
	if n := w.RunCount(); n != 0 {
		t.Fatalf("runs = %d, want 0", n)
	}
	c = w.Comment(acct, media, "ann", "LINK!")
	if got := w.Outcome(c); got != "matched" {
		t.Fatalf("outcome = %q, want matched", got)
	}
	run := w.RunOf(wf, "ann")
	if run.Step != "greeting" || run.State != "Queued" || run.Origin != "comment" || run.Attempt != 1 ||
		run.CommentID == nil || *run.CommentID != c || len(run.Steps) != 3 {
		t.Fatalf("run = %+v", run)
	}
}

func TestRoute_PausedWorkflowHeld(t *testing.T) {
	w := New(t)
	acct := w.Account("creator")
	wf, media := w.Reel(acct, ReelOpts{Paused: true})
	c := w.Comment(acct, media, "ann", "hi")
	if got := w.Outcome(c); got != "matched" {
		t.Fatalf("outcome = %q, want matched", got)
	}
	if run := w.RunOf(wf, "ann"); run.State != "Held" {
		t.Fatalf("state = %s, want Held", run.State)
	}
}
