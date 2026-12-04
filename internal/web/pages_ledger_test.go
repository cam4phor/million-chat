package web_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func mustContain(t *testing.T, body string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(body, w) {
			t.Errorf("page lacks %q", w)
		}
	}
}

func TestLedgerPage(t *testing.T) {
	a := newAPIEnv(t)
	wf := a.workflow(t, a.acct, "m1")
	failed, _, _ := a.seedRun(t, wf, "ann", "Failed", "greeting", "private_reply", t0.Add(-time.Hour))
	a.exec(t, `INSERT INTO run_steps (run_id, step, attempt, state, meta_error_code, done_at) VALUES
		($1, 'public_reply', 1, 'sent', 0, $2), ($1, 'greeting', 1, 'failed', 551, $2)`, failed, t0)
	done, _, _ := a.seedRun(t, wf, "bob", "Done", "link", "send_api", t0.Add(-2*time.Hour))
	a.exec(t, `INSERT INTO run_steps (run_id, step, attempt, state, done_at) VALUES ($1, 'greeting', 1, 'uncertain', $2)`, done, t0)
	q1, _, _ := a.seedRun(t, wf, "cy", "Queued", "greeting", "private_reply", t0.Add(-3*time.Minute))
	_ = q1
	a.seedRun(t, wf, "dee", "Queued", "greeting", "private_reply", t0.Add(-2*time.Minute))
	a.exec(t, `INSERT INTO comments (comment_id, ig_account_id, media_id, contact_id, text, commented_at, received_at, outcome)
		SELECT 'c_rep', $1, 'm1', id, 'again please', $2, $2, 'repeat' FROM contacts WHERE username = 'ann'`, a.acct, t0)
	a.exec(t, `INSERT INTO comments (comment_id, ig_account_id, media_id, contact_id, text, commented_at, received_at, outcome)
		SELECT 'c_nw', $1, 'm1', id, 'early bird', $2, $2, 'no_workflow' FROM contacts WHERE username = 'bob'`, a.acct, t0.Add(-time.Hour))

	rec := a.get(a.wfPath(wf, "/ledger"))
	if rec.Code != http.StatusOK {
		t.Fatalf("ledger = %d %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	mustContain(t, body, "matched", "repeat", "no_workflow", "again please", "early bird",
		"person unavailable", "delivery uncertain", "sent", "failed",
		"Place in line: 1", "Place in line: 2", "Replay")
	// Replay only for the failed run with a retryable step.
	if n := strings.Count(body, "/replay"); n != 1 {
		t.Errorf("%d replay forms, want 1 (only the failed run)", n)
	}
	if !strings.Contains(body, "/runs/"+itoa(failed)+"/replay") {
		t.Errorf("no replay form for the failed run")
	}

	rec = a.postForm("/runs/"+itoa(failed)+"/replay", nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != a.wfPath(wf, "/ledger") {
		t.Fatalf("replay = %d -> %q %s", rec.Code, rec.Header().Get("Location"), rec.Body)
	}
	if n := a.count(t, `SELECT count(*) FROM runs WHERE id = $1 AND state = 'Queued' AND attempt = 2`, failed); n != 1 {
		t.Errorf("run not replayed")
	}
	// A run that cannot be replayed shows the engine's words, not a raw 409.
	rec = a.postForm("/runs/"+itoa(done)+"/replay", nil)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "can be replayed") {
		t.Errorf("replay of Done = %d %s", rec.Code, rec.Body)
	}
}

func TestTestRunFilter(t *testing.T) {
	a := newAPIEnv(t)
	wf := a.workflow(t, a.acct, "m1")
	_, annID, _ := a.seedRun(t, wf, "ann", "Done", "link", "send_api", t0.Add(-time.Hour))
	calling, _, _ := a.seedRun(t, wf, "bob", "Calling", "greeting", "private_reply", t0.Add(-time.Hour))
	annRun := a.count(t, `SELECT id FROM runs WHERE contact_id = $1`, annID)

	rec := a.get(a.wfPath(wf, "/ledger") + "?contact=" + itoa(annID))
	if rec.Code != http.StatusOK {
		t.Fatalf("test run = %d %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	mustContain(t, body, "ann", "Reset test commenter", "/runs/"+itoa(int64(annRun))+"/reset")
	if strings.Contains(body, "link please") && strings.Count(body, "link please") > 1 {
		t.Errorf("another commenter is shown")
	}
	if strings.Contains(body, ">bob<") || strings.Contains(body, "c_bob") {
		t.Errorf("bob shown on ann's test run")
	}

	rec = a.postForm("/runs/"+itoa(int64(annRun))+"/reset", nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != a.wfPath(wf, "/ledger")+"?contact="+itoa(annID) {
		t.Fatalf("reset = %d -> %q", rec.Code, rec.Header().Get("Location"))
	}
	if n := a.count(t, `SELECT count(*) FROM runs WHERE id = $1`, annRun); n != 0 {
		t.Errorf("run not reset")
	}
	rec = a.postForm("/runs/"+itoa(calling)+"/reset", nil)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "A message is being sent right now. Try again in a minute.") {
		t.Errorf("reset while Calling = %d %s", rec.Code, rec.Body)
	}
	if rec := a.get(a.wfPath(wf, "/ledger") + "?contact=999999"); rec.Code != http.StatusNotFound {
		t.Errorf("foreign contact = %d, want 404", rec.Code)
	}
}

func TestQueuesPage(t *testing.T) {
	a := newAPIEnv(t)
	wf := a.workflow(t, a.acct, "m1")
	a.seedRun(t, wf, "ann", "Queued", "greeting", "private_reply", t0)
	body := a.get("/queues").Body.String()
	mustContain(t, body, igProfile, "Estimated wait", "Backlog", "Greeting rate", "Sent in the last hour", "Webhook")
	if strings.Contains(body, "Didn't get the link?") || strings.Contains(body, "Didn&#39;t get the link?") {
		t.Errorf("fallback shown at a short wait")
	}

	a.exec(t, `UPDATE rate_buckets SET rate = 100 WHERE ig_account_id = $1`, a.acct)
	a.exec(t, `WITH c AS (INSERT INTO contacts (ig_account_id, ig_user_id) SELECT $1, 'bulk' || g FROM generate_series(1, 2500) g RETURNING id)
		INSERT INTO runs (workflow_id, steps, ig_account_id, contact_id, origin, state, step, limit_kind, created_at, due_at)
		SELECT $2, '[]', $1, id, 'comment', 'Queued', 'greeting', 'private_reply', $3, $3 FROM c`, a.acct, wf, t0)
	body = a.get("/queues").Body.String()
	mustContain(t, body, "DM me LINK", "set a DM keyword")

	a.exec(t, `UPDATE workflows SET dm_keyword = 'guide' WHERE id = $1`, wf)
	body = a.get("/queues").Body.String()
	mustContain(t, body, "DM me GUIDE")
	if strings.Contains(body, "set a DM keyword") {
		t.Errorf("keyword note shown although a DM keyword exists")
	}
}

func TestSettings_Ceiling(t *testing.T) {
	a := newAPIEnv(t)
	body := a.get("/settings").Body.String()
	mustContain(t, body, igProfile, "/auth/instagram/start", "/settings/accounts/"+itoa(a.acct)+"/ceiling",
		"/settings/accounts/"+itoa(a.acct)+"/disconnect", "Sign out", "Disconnect")
	path := "/settings/accounts/" + itoa(a.acct) + "/ceiling"

	rec := a.postForm(path, url.Values{"ceiling": {"800"}})
	if rec.Code != http.StatusUnprocessableEntity && rec.Code != http.StatusBadRequest {
		t.Errorf("800 = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "The greeting ceiling must be between 100 and 750 per hour.") {
		t.Errorf("800 message: %s", rec.Body)
	}
	if a.count(t, `SELECT ceiling FROM rate_buckets WHERE ig_account_id = $1 AND limit_kind = 'private_reply'`, a.acct) != 750 {
		t.Errorf("ceiling changed by a refused save")
	}

	a.exec(t, `UPDATE rate_buckets SET rate = 600 WHERE ig_account_id = $1 AND limit_kind = 'private_reply'`, a.acct)
	rec = a.postForm(path, url.Values{"ceiling": {"500"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings" {
		t.Fatalf("500 = %d -> %q %s", rec.Code, rec.Header().Get("Location"), rec.Body)
	}
	q := `SELECT %s FROM rate_buckets WHERE ig_account_id = $1 AND limit_kind = 'private_reply'`
	if c, r := a.count(t, strings.Replace(q, "%s", "ceiling", 1), a.acct), a.count(t, strings.Replace(q, "%s", "rate", 1), a.acct); c != 500 || r != 500 {
		t.Errorf("ceiling %d rate %d, want 500/500 (rate lowered to the ceiling)", c, r)
	}
	// A lower rate is never raised.
	a.exec(t, `UPDATE rate_buckets SET rate = 150 WHERE ig_account_id = $1 AND limit_kind = 'private_reply'`, a.acct)
	a.postForm(path, url.Values{"ceiling": {"300"}})
	if r := a.count(t, strings.Replace(q, "%s", "rate", 1), a.acct); r != 150 {
		t.Errorf("rate %d, want 150 unchanged", r)
	}
	if rec := a.postForm(path, url.Values{"ceiling": {"abc"}}); !strings.Contains(rec.Body.String(), "between 100 and 750") {
		t.Errorf("non-number: %s", rec.Body)
	}
	if rec := a.postForm("/settings/accounts/999999/ceiling", url.Values{"ceiling": {"300"}}); rec.Code != http.StatusNotFound {
		t.Errorf("foreign account = %d, want 404", rec.Code)
	}
}

func TestSettings_Disconnect(t *testing.T) {
	a := newAPIEnv(t)
	rec := a.postForm("/settings/accounts/"+itoa(a.acct)+"/disconnect", nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings" {
		t.Fatalf("disconnect = %d -> %q", rec.Code, rec.Header().Get("Location"))
	}
	if n := a.count(t, `SELECT count(*) FROM ig_accounts WHERE id = $1 AND status = 'disconnected'`, a.acct); n != 1 {
		t.Errorf("account not disconnected")
	}
}

func TestLedgerPages_OtherWorkspace404(t *testing.T) {
	a := newAPIEnv(t)
	other := a.otherWorkspace(t)
	var acct, wf int64
	if err := a.pool.QueryRow(context.Background(), `INSERT INTO ig_accounts (workspace_id, ig_user_id) VALUES ($1, 'other-ig') RETURNING id`, other).Scan(&acct); err != nil {
		t.Fatal(err)
	}
	wf = a.workflow(t, acct, "mx")
	run, _, _ := a.seedRun(t, wf, "zed", "Failed", "greeting", "private_reply", t0)
	for _, rec := range []*httptest.ResponseRecorder{a.get(a.wfPath(wf, "/ledger")), a.postForm("/runs/"+itoa(run)+"/replay", nil),
		a.postForm("/runs/"+itoa(run)+"/reset", nil), a.postForm("/settings/accounts/"+itoa(acct)+"/disconnect", nil)} {
		if rec.Code != http.StatusNotFound {
			t.Errorf("foreign object = %d, want 404", rec.Code)
		}
	}
}
