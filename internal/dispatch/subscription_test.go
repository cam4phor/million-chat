package dispatch_test

import (
	"errors"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/scenario"
)

func count(t *testing.T, w *scenario.World, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := w.Pool.QueryRow(w.Ctx, sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func kinds(w *scenario.World, k metafake.CallKind) []metafake.Call {
	var out []metafake.Call
	for _, c := range w.Meta.Calls() {
		if c.Kind == k {
			out = append(out, c)
		}
	}
	return out
}

func cmt(id, media, from string, at time.Time) meta.Comment {
	return meta.Comment{ID: id, MediaID: media, FromID: from, Text: "link", CommentedAt: at}
}

// TestBackfill_DeadlineFromCommentedAt (Review Focus 5): a backfilled comment
// keeps Meta's commented_at, so a 6-day-old comment has 12 h left.
func TestBackfill_DeadlineFromCommentedAt(t *testing.T) {
	w := scenario.New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, scenario.ReelOpts{})
	old := w.Clock.Now().Add(-144 * time.Hour)
	w.Meta.AddComment(acct, cmt("old_1", media, "ann", old))
	// Meta lists a comment only if it is not before since, so the outage
	// started a week ago.
	week := w.Clock.Now().Add(-7 * 24 * time.Hour)
	w.SetLastSubscribedOK(acct, &week)
	w.Meta.SetSubscribed(acct, false)

	if err := w.CheckSubscriptions(); err != nil {
		t.Fatal(err)
	}
	var got time.Time
	if err := w.Pool.QueryRow(w.Ctx, `SELECT commented_at FROM comments WHERE comment_id = 'old_1'`).Scan(&got); err != nil || !got.Equal(old) {
		t.Fatalf("commented_at = %v (err %v), want %v", got, err, old)
	}
	run := w.RunOf(wf, "ann")
	if run.CommentID == nil || *run.CommentID != "old_1" {
		t.Fatalf("run = %+v, want a run for old_1", run)
	}
	if d := engine.Deadline(model.StepGreeting, run, model.Contact{}, got); !d.Equal(w.Clock.Now().Add(12 * time.Hour)) {
		t.Fatalf("greeting deadline = %v, want now + 12 h = %v", d, w.Clock.Now().Add(12*time.Hour))
	}
}

// Review item 5: a single missed webhook is picked up by the next check, even
// when the account stayed subscribed and the last check was recent. The live
// script reconciles every 30 minutes.
func TestCheck_SubscribedAndRecent_Reconciles(t *testing.T) {
	w := scenario.New(t)
	acct := w.Account("acct")
	_, media := w.Reel(acct, scenario.ReelOpts{})
	last := w.Clock.Now()
	w.Clock.Advance(30 * time.Minute)
	w.Meta.AddComment(acct, cmt("missed", media, "ann", last.Add(10*time.Minute)))
	if err := w.CheckSubscriptions(); err != nil {
		t.Fatal(err)
	}
	if n := len(kinds(w, metafake.KindSubscribe)); n != 0 {
		t.Fatalf("subscribe calls = %d, want 0", n)
	}
	if n := count(t, w, `SELECT count(*) FROM comments WHERE comment_id = 'missed'`); n != 1 {
		t.Fatalf("missed comment stored %d times, want 1", n)
	}
	if got := w.LastSubscribedOK(acct); got == nil || !got.Equal(w.Clock.Now()) {
		t.Fatalf("last_subscribed_ok = %v, want now (a clean check refreshes it)", got)
	}
}

// Review item 9: one listed comment without a sender id is skipped; the
// others are still stored and the check succeeds.
func TestCheck_CommentWithoutSenderSkipped(t *testing.T) {
	w := scenario.New(t)
	acct := w.Account("acct")
	_, media := w.Reel(acct, scenario.ReelOpts{})
	last := w.Clock.Now()
	w.Clock.Advance(30 * time.Minute)
	w.Meta.AddComment(acct, cmt("good", media, "ann", last.Add(time.Minute)))
	w.Meta.AddComment(acct, cmt("nosender", media, "", last.Add(2*time.Minute)))
	if err := w.CheckSubscriptions(); err != nil {
		t.Fatalf("CheckSubscriptions = %v, want nil", err)
	}
	if n := count(t, w, `SELECT count(*) FROM comments`); n != 1 {
		t.Fatalf("comments = %d, want 1", n)
	}
}

func TestCheck_NullLastOK_JustSet(t *testing.T) {
	w := scenario.New(t)
	acct := w.Account("acct")
	w.Reel(acct, scenario.ReelOpts{})
	w.SetLastSubscribedOK(acct, nil)
	if err := w.CheckSubscriptions(); err != nil {
		t.Fatal(err)
	}
	if n := len(kinds(w, metafake.KindListComments)); n != 0 {
		t.Fatalf("list_comments calls = %d, want 0", n)
	}
	if got := w.LastSubscribedOK(acct); got == nil || !got.Equal(w.Clock.Now()) {
		t.Fatalf("last_subscribed_ok = %v, want now", got)
	}
}

// Backfill lists active and paused workflows' media only, from
// last_subscribed_ok - 1 h.
func TestCheck_BackfillMediaAndSince(t *testing.T) {
	w := scenario.New(t)
	acct := w.Account("acct")
	_, active := w.Reel(acct, scenario.ReelOpts{})
	_, paused := w.Reel(acct, scenario.ReelOpts{Paused: true})
	wfOff, off := w.Reel(acct, scenario.ReelOpts{})
	if _, err := w.Pool.Exec(w.Ctx, `UPDATE workflows SET status = 'unpublished' WHERE id = $1`, wfOff); err != nil {
		t.Fatal(err)
	}
	last := w.Clock.Now()
	w.Clock.Advance(2 * time.Hour)
	if err := w.CheckSubscriptions(); err != nil {
		t.Fatal(err)
	}
	listed := map[string]time.Time{}
	for _, c := range kinds(w, metafake.KindListComments) {
		listed[c.MediaID] = c.Since
	}
	if len(listed) != 2 || !listed[active].Equal(last.Add(-time.Hour)) || !listed[paused].Equal(last.Add(-time.Hour)) {
		t.Fatalf("listed = %v, want %s and %s since %v (not %s)", listed, active, paused, last.Add(-time.Hour), off)
	}
}

// A failed backfill leaves last_subscribed_ok alone so the next hour retries;
// the account's transaction rolls back, so the retry stores everything.
func TestCheck_FailedBackfillRetries(t *testing.T) {
	w := scenario.New(t)
	acct := w.Account("acct")
	_, media := w.Reel(acct, scenario.ReelOpts{})
	last := w.Clock.Now()
	w.Clock.Advance(2 * time.Hour)
	w.Meta.AddComment(acct, cmt("c1", media, "ann", last.Add(time.Minute)))
	w.Meta.Script(metafake.KindListComments, "", errors.New("boom"))

	if err := w.CheckSubscriptions(); err == nil {
		t.Fatal("CheckSubscriptions = nil, want the backfill error")
	}
	if got := w.LastSubscribedOK(acct); got == nil || !got.Equal(last) {
		t.Fatalf("last_subscribed_ok = %v, want unchanged %v", got, last)
	}
	w.Clock.Advance(time.Hour)
	if err := w.CheckSubscriptions(); err != nil {
		t.Fatal(err)
	}
	if n := count(t, w, `SELECT count(*) FROM comments`); n != 1 {
		t.Fatalf("comments = %d, want 1", n)
	}
	if got := w.LastSubscribedOK(acct); got == nil || !got.Equal(w.Clock.Now()) {
		t.Fatalf("last_subscribed_ok = %v, want now", got)
	}
}

// One account's failure does not stop the others.
func TestCheck_AccountErrorsAreIsolated(t *testing.T) {
	w := scenario.New(t)
	a := w.Account("a")
	b := w.Account("b")
	w.Meta.SetSubscribed(a, false)
	w.Meta.SetSubscribed(b, false)
	w.Meta.Script(metafake.KindSubscribe, "", errors.New("boom")) // first Subscribe fails (account a)
	w.Clock.Advance(2 * time.Hour)
	before := w.Clock.Now().Add(-2 * time.Hour)

	if err := w.CheckSubscriptions(); err == nil {
		t.Fatal("CheckSubscriptions = nil, want a's error")
	}
	if got := w.LastSubscribedOK(a); got == nil || !got.Equal(before) {
		t.Fatalf("a last_subscribed_ok = %v, want unchanged %v", got, before)
	}
	if got := w.LastSubscribedOK(b); got == nil || !got.Equal(w.Clock.Now()) {
		t.Fatalf("b last_subscribed_ok = %v, want now", got)
	}
}

// A backfilled comment (no username in Meta's listing) must not blank the
// username a contact already has.
func TestBackfill_KeepsContactUsername(t *testing.T) {
	w := scenario.New(t)
	acct := w.Account("acct")
	_, media := w.Reel(acct, scenario.ReelOpts{})
	w.Comment(acct, media, "ann", "link") // webhook comment carries username "ann"
	if _, err := w.Pool.Exec(w.Ctx, `UPDATE contacts SET username = 'ann_real' WHERE ig_user_id = 'ann'`); err != nil {
		t.Fatal(err)
	}
	w.Clock.Advance(2 * time.Hour)
	w.Meta.AddComment(acct, cmt("gap_1", media, "ann", w.Clock.Now().Add(-time.Hour)))
	if err := w.CheckSubscriptions(); err != nil {
		t.Fatal(err)
	}
	if n := count(t, w, `SELECT count(*) FROM comments WHERE comment_id = 'gap_1'`); n != 1 {
		t.Fatalf("gap_1 stored %d times, want 1", n)
	}
	var got string
	if err := w.Pool.QueryRow(w.Ctx, `SELECT username FROM contacts WHERE ig_user_id = 'ann'`).Scan(&got); err != nil || got != "ann_real" {
		t.Fatalf("username = %q (err %v), want ann_real", got, err)
	}
}

// While ListComments is in flight no transaction holds a comment row: a
// webhook storing a comment the check already listed does not block.
func TestCheck_NoTransactionAcrossMetaCalls(t *testing.T) {
	w := scenario.New(t)
	acct := w.Account("acct")
	_, mediaA := w.Reel(acct, scenario.ReelOpts{})
	_, mediaB := w.Reel(acct, scenario.ReelOpts{})
	w.Clock.Advance(2 * time.Hour)
	// "comment_1" is the id the World gives its first webhook comment.
	w.Meta.AddComment(acct, cmt("comment_1", mediaA, "ann", w.Clock.Now().Add(-time.Hour)))
	entered, release := make(chan struct{}), make(chan struct{})
	w.Meta.OnListComments(func(media string) {
		if media == mediaB {
			close(entered)
			<-release
		}
	})
	checked := make(chan error, 1)
	go func() { checked <- w.CheckSubscriptions() }()
	<-entered // media A is listed; media B's call is in flight

	posted := make(chan struct{})
	go func() { w.Comment(acct, mediaA, "ann", "link"); close(posted) }()
	select {
	case <-posted:
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("webhook for an already-listed comment blocked while ListComments was in flight")
	}
	close(release)
	if err := <-checked; err != nil {
		t.Fatal(err)
	}
	if n := count(t, w, `SELECT count(*) FROM comments`); n != 1 {
		t.Fatalf("comments = %d, want 1", n)
	}
}

// R42: the normal hourly cadence. The check at T0 sees the account
// subscribed; the app drops at T0+10m; a comment lands in the gap at T0+20m;
// the check at T0+60m finds it unsubscribed, resubscribes once and backfills
// the gap although last_subscribed_ok is only 1 h old.
func TestCheck_HourlyResubscribeBackfills(t *testing.T) {
	w := scenario.New(t)
	acct := w.Account("acct")
	_, media := w.Reel(acct, scenario.ReelOpts{})
	if err := w.CheckSubscriptions(); err != nil { // T0: subscribed
		t.Fatal(err)
	}
	t0 := w.Clock.Now()
	w.Clock.Advance(10 * time.Minute)
	w.Meta.SetSubscribed(acct, false) // T0+10m: the app drops
	gapAt := t0.Add(20 * time.Minute)
	w.Meta.AddComment(acct, cmt("gap_1", media, "ann", gapAt))
	w.Clock.Advance(50 * time.Minute) // T0+60m: the next hourly check

	if err := w.CheckSubscriptions(); err != nil {
		t.Fatal(err)
	}
	if n := len(kinds(w, metafake.KindSubscribe)); n != 1 {
		t.Fatalf("subscribe calls = %d, want 1", n)
	}
	// Every check lists (review item 5); the one at T0+60m covers the gap.
	lists := kinds(w, metafake.KindListComments)
	if last := lists[len(lists)-1]; last.MediaID != media || !last.Since.Equal(t0.Add(-time.Hour)) {
		t.Fatalf("list_comments calls = %+v, want the last for %s since %v", lists, media, t0.Add(-time.Hour))
	}
	var got time.Time
	if err := w.Pool.QueryRow(w.Ctx, `SELECT commented_at FROM comments WHERE comment_id = 'gap_1'`).Scan(&got); err != nil || !got.Equal(gapAt) {
		t.Fatalf("gap_1 commented_at = %v (err %v), want %v", got, err, gapAt)
	}
	if got := w.LastSubscribedOK(acct); got == nil || !got.Equal(w.Clock.Now()) {
		t.Fatalf("last_subscribed_ok = %v, want now", got)
	}
}

func setStatus(w *scenario.World, acct int64, status string) {
	w.T.Helper()
	if _, err := w.Pool.Exec(w.Ctx, `UPDATE ig_accounts SET status = $2 WHERE id = $1`, acct, status); err != nil {
		w.T.Fatal(err)
	}
}

func statusOf(w *scenario.World, acct int64) string {
	w.T.Helper()
	var s string
	if err := w.Pool.QueryRow(w.Ctx, `SELECT status FROM ig_accounts WHERE id = $1`, acct).Scan(&s); err != nil {
		w.T.Fatal(err)
	}
	return s
}

// Connect leaves an account unsubscribed when its Subscribe failed; the hourly
// check retries it and, once subscribed, makes it active.
func TestCheckSubscriptions_RetriesUnsubscribedAccount(t *testing.T) {
	w := scenario.New(t)
	acct := w.Account("acct")
	setStatus(w, acct, "unsubscribed")
	w.SetLastSubscribedOK(acct, nil)
	w.Meta.SetSubscribed(acct, false)

	if err := w.CheckSubscriptions(); err != nil {
		t.Fatal(err)
	}
	if n := len(kinds(w, metafake.KindSubscribe)); n != 1 {
		t.Fatalf("subscribe calls = %d, want 1", n)
	}
	if got := statusOf(w, acct); got != "active" {
		t.Fatalf("status = %q, want active", got)
	}
	if w.LastSubscribedOK(acct) == nil {
		t.Fatal("last_subscribed_ok not set")
	}
}

// A failed retry leaves the account unsubscribed for the next hour's check.
func TestCheckSubscriptions_UnsubscribedStaysWhenSubscribeFails(t *testing.T) {
	w := scenario.New(t)
	acct := w.Account("acct")
	setStatus(w, acct, "unsubscribed")
	w.Meta.SetSubscribed(acct, false)
	w.Meta.Script(metafake.KindSubscribe, "", errors.New("meta down"))

	if err := w.CheckSubscriptions(); err == nil {
		t.Fatal("want the subscribe error")
	}
	if got := statusOf(w, acct); got != "unsubscribed" {
		t.Fatalf("status = %q, want unsubscribed", got)
	}
}

// Disconnected, deauthorized and token_expired accounts are never resubscribed.
func TestCheckSubscriptions_SkipsClosedAccounts(t *testing.T) {
	for _, status := range []string{"disconnected", "deauthorized", "token_expired", "token_unreadable"} {
		t.Run(status, func(t *testing.T) {
			w := scenario.New(t)
			acct := w.Account("acct")
			setStatus(w, acct, status)
			w.Meta.SetSubscribed(acct, false)

			if err := w.CheckSubscriptions(); err != nil {
				t.Fatal(err)
			}
			if n := len(w.Meta.Calls()); n != 0 {
				t.Fatalf("meta calls = %v, want none", w.Meta.Calls())
			}
			if got := statusOf(w, acct); got != status {
				t.Fatalf("status = %q, want %q", got, status)
			}
		})
	}
}
