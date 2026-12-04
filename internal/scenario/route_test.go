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

// R56: a draft workflow (created by the API, never published) is treated
// exactly like an unpublished one, even if its live steps are filled in.
func TestRoute_DraftWorkflow(t *testing.T) {
	w := New(t)
	acct := w.Account("creator")
	_, media := w.Reel(acct, ReelOpts{})
	w.exec(`UPDATE workflows SET status = 'draft', published_at = NULL WHERE media_id = $1`, media)
	c := w.Comment(acct, media, "ann", "link")
	if got := w.Outcome(c); got != "no_workflow" {
		t.Fatalf("draft: outcome = %q, want no_workflow", got)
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

// TestTap_WrongSenderRejected: a tap is accepted only from the run's own
// contact, on the run's own account.
func TestTap_WrongSenderRejected(t *testing.T) {
	w := New(t)
	acct := w.Account("creator")
	other := w.Account("other")
	wf, media := w.Reel(acct, ReelOpts{})
	w.Comment(acct, media, "riya", "link")
	run := w.RunOf(wf, "riya")
	w.sentWaiting(run.ID, "greeting")
	before := w.RunOf(wf, "riya")

	w.Tap(acct, "mallory", w.Payload(run.ID, "greeting")) // another person
	w.Tap(other, "riya", w.Payload(run.ID, "greeting"))   // another account's entry
	w.Tap(acct, "riya", "r:999999:greeting")              // no such run
	w.Tap(acct, "riya", "r:notanumber:greeting")          // malformed
	sameRun(t, before, w.RunOf(wf, "riya"))
	var windows int
	if err := w.Pool.QueryRow(w.Ctx, `SELECT count(*) FROM contacts WHERE window_until IS NOT NULL`).Scan(&windows); err != nil {
		t.Fatal(err)
	}
	if windows != 0 {
		t.Fatalf("contacts with a window = %d, want 0 (rejected taps do not open it)", windows)
	}

	w.Tap(acct, "riya", w.Payload(run.ID, "greeting"))
	if after := w.RunOf(wf, "riya"); after.Step != "follow_check" {
		t.Fatalf("riya's own tap: run = %+v, want follow_check", after)
	}
}
