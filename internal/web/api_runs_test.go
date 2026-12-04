package web_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// ledgerRow is one GET /api/runs row as the client reads it.
type ledgerRow struct {
	RunID   int64 `json:"run_id"`
	Contact struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
	} `json:"contact"`
	Comment *struct {
		ID          string    `json:"id"`
		Text        string    `json:"text"`
		CommentedAt time.Time `json:"commented_at"`
		Outcome     string    `json:"outcome"`
	} `json:"comment"`
	State          string `json:"state"`
	Step           string `json:"step"`
	Place          *int   `json:"place"`
	EstimatedWaitS *int64 `json:"estimated_wait_s"`
	Steps          []struct {
		Step      string    `json:"step"`
		Attempt   int       `json:"attempt"`
		State     string    `json:"state"`
		ErrorText string    `json:"error_text"`
		At        time.Time `json:"at"`
	} `json:"steps"`
	Events []struct {
		Kind string    `json:"kind"`
		Code int       `json:"code"`
		At   time.Time `json:"at"`
	} `json:"events"`
}

// workflow inserts an active workflow on the reel of acct.
func (a *aenv) workflow(t *testing.T, acct int64, media string) int64 {
	t.Helper()
	var id int64
	if err := a.pool.QueryRow(context.Background(), `INSERT INTO workflows (ig_account_id, media_id, live_steps, status, published_at)
		VALUES ($1, $2, $3, 'active', $4) RETURNING id`, acct, media, steps(greetStep, followStep, linkStep), t0).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// seedRun inserts a contact (user), the comment it made on the workflow's
// reel and its run in state on step, created at created.
func (a *aenv) seedRun(t *testing.T, wf int64, user, state, step, kind string, created time.Time) (runID, contact int64, comment string) {
	t.Helper()
	ctx := context.Background()
	comment = "c_" + user
	err := a.pool.QueryRow(ctx, `WITH w AS (SELECT ig_account_id, media_id, live_steps FROM workflows WHERE id = $1),
		ct AS (INSERT INTO contacts (ig_account_id, ig_user_id, username) SELECT ig_account_id, $2, $2 FROM w RETURNING id, ig_account_id),
		cm AS (INSERT INTO comments (comment_id, ig_account_id, media_id, contact_id, text, commented_at, received_at, outcome)
			SELECT $3, w.ig_account_id, w.media_id, ct.id, 'link please', $7, $7, 'matched' FROM w, ct RETURNING comment_id)
		INSERT INTO runs (workflow_id, comment_id, steps, ig_account_id, contact_id, origin, state, step, limit_kind, created_at, due_at)
		SELECT $1, cm.comment_id, w.live_steps, w.ig_account_id, ct.id, 'comment', $4, $5, $6, $7, $7 FROM w, ct, cm
		RETURNING id, contact_id`, wf, user, comment, state, step, kind, created).Scan(&runID, &contact)
	if err != nil {
		t.Fatal(err)
	}
	return runID, contact, comment
}

func (a *aenv) ledger(t *testing.T, query string) []ledgerRow {
	t.Helper()
	rec := a.call("GET", "/api/runs"+query, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/runs%s = %d %s", query, rec.Code, rec.Body)
	}
	return decodeBody[[]ledgerRow](t, rec)
}

func TestRuns_Ledger(t *testing.T) {
	a := newAPIEnv(t)
	wf := a.workflow(t, a.acct, "m1")
	var queued []int64
	for i, u := range []string{"ann", "bob", "cy"} {
		id, _, _ := a.seedRun(t, wf, u, "Queued", "greeting", "private_reply", t0.Add(time.Duration(i-10)*time.Minute))
		queued = append(queued, id)
	}
	failed, dee, _ := a.seedRun(t, wf, "dee", "Failed", "link", "send_api", t0.Add(-time.Hour))
	a.exec(t, `INSERT INTO run_steps (run_id, step, attempt, state, meta_error_code, meta_error_subcode, done_at) VALUES
		($1, 'greeting', 1, 'sent', 0, 0, $2), ($1, 'link', 2, 'failed', 100, 2534001, $3), ($1, 'follow_check', 2, 'skipped', 0, 0, $3)`,
		failed, t0.Add(-50*time.Minute), t0.Add(-40*time.Minute))
	a.exec(t, `INSERT INTO run_events (run_id, step, attempt, kind, code, at) VALUES ($1, 'greeting', 1, 'throttle', 4, $2)`,
		failed, t0.Add(-55*time.Minute))
	// Another workflow's Held run on the same account is behind them in line:
	// it is not in this workflow's ledger, and its place counts them.
	other := a.workflow(t, a.acct, "m2")
	eve, _, _ := a.seedRun(t, other, "eve", "Held", "greeting", "private_reply", t0.Add(-5*time.Minute))

	rows := a.ledger(t, "?workflow="+itoa(wf))
	if len(rows) != 4 || rows[0].RunID != failed || rows[1].RunID != queued[2] || rows[3].RunID != queued[0] {
		t.Fatalf("rows = %+v, want 4 newest first", rows)
	}
	// 200/h is 18 s per release.
	for i, want := range []struct {
		place int
		wait  int64
	}{{3, 54}, {2, 36}, {1, 18}} {
		r := rows[i+1]
		if r.Place == nil || *r.Place != want.place || r.EstimatedWaitS == nil || *r.EstimatedWaitS != want.wait {
			t.Errorf("run %d place %v wait %v, want %d / %d s", r.RunID, r.Place, r.EstimatedWaitS, want.place, want.wait)
		}
	}
	f := rows[0]
	if f.Place != nil || f.EstimatedWaitS != nil || f.State != "Failed" || f.Step != "link" ||
		f.Contact.ID != dee || f.Contact.Username != "dee" || f.Comment == nil || f.Comment.ID != "c_dee" ||
		f.Comment.Text != "link please" || f.Comment.Outcome != "matched" || !f.Comment.CommentedAt.Equal(t0.Add(-time.Hour)) {
		t.Fatalf("failed row = %+v", f)
	}
	if len(f.Steps) != 3 || f.Steps[0].Step != "greeting" || f.Steps[0].ErrorText != "" ||
		f.Steps[1].Step != "follow_check" || f.Steps[1].State != "skipped" || f.Steps[1].ErrorText != "skipped (pace)" ||
		f.Steps[2].Step != "link" || f.Steps[2].Attempt != 2 || f.Steps[2].State != "failed" ||
		f.Steps[2].ErrorText != "person unavailable" || !f.Steps[2].At.Equal(t0.Add(-40*time.Minute)) {
		t.Fatalf("steps = %+v", f.Steps)
	}
	if len(f.Events) != 1 || f.Events[0].Kind != "throttle" || f.Events[0].Code != 4 || !f.Events[0].At.Equal(t0.Add(-55*time.Minute)) {
		t.Fatalf("events = %+v", f.Events)
	}
	if rows[1].Steps == nil || rows[1].Events == nil {
		t.Errorf("a run with no rows has steps %v events %v, want empty lists", rows[1].Steps, rows[1].Events)
	}

	// Filters: contact (the Test run screen), state, before; no workflow is
	// the whole workspace.
	if got := a.ledger(t, "?workflow="+itoa(wf)+"&contact="+itoa(dee)); len(got) != 1 || got[0].RunID != failed {
		t.Errorf("contact filter = %+v", got)
	}
	if got := a.ledger(t, "?state=Queued"); len(got) != 3 {
		t.Errorf("state filter = %d rows, want 3", len(got))
	}
	if got := a.ledger(t, "?workflow="+itoa(wf)+"&before="+itoa(queued[1])); len(got) != 1 || got[0].RunID != queued[0] {
		t.Errorf("before filter = %+v", got)
	}
	all := a.ledger(t, "")
	if len(all) != 5 || all[0].RunID != eve || all[0].Place == nil || *all[0].Place != 4 || *all[0].EstimatedWaitS != 72 {
		t.Errorf("all runs = %+v, want 5 rows, eve (Held) 4th in line", all)
	}
	for _, q := range []string{"?workflow=x", "?contact=1.5", "?before=-", "?state=Nope"} {
		if rec := a.call("GET", "/api/runs"+q, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("GET /api/runs%s = %d %s, want 400", q, rec.Code, rec.Body)
		}
	}
}

func TestRuns_LedgerUncertainAndLimit(t *testing.T) {
	a := newAPIEnv(t)
	wf := a.workflow(t, a.acct, "m1")
	id, _, _ := a.seedRun(t, wf, "ann", "Failed", "link", "send_api", t0)
	a.exec(t, `INSERT INTO run_steps (run_id, step, attempt, state, meta_error_code, done_at) VALUES ($1, 'link', 1, 'uncertain', 1, $2)`, id, t0)
	rows := a.ledger(t, "?workflow="+itoa(wf))
	if len(rows) != 1 || len(rows[0].Steps) != 1 || rows[0].Steps[0].ErrorText != "delivery uncertain" {
		t.Fatalf("rows = %+v, want the link 'delivery uncertain'", rows)
	}
	for i := 0; i < 105; i++ {
		a.seedRun(t, wf, fmt.Sprintf("u%03d", i), "Done", "link", "send_api", t0)
	}
	if got := a.ledger(t, "?workflow="+itoa(wf)); len(got) != 100 {
		t.Errorf("rows = %d, want at most 100", len(got))
	}
}

func TestComments_List(t *testing.T) {
	a := newAPIEnv(t)
	wf := a.workflow(t, a.acct, "m1")
	run, contact, _ := a.seedRun(t, wf, "ann", "Waiting", "greeting", "private_reply", t0.Add(-time.Hour))
	a.exec(t, `INSERT INTO comments (comment_id, ig_account_id, media_id, contact_id, text, commented_at, received_at, outcome) VALUES
		('c_rep', $1, 'm1', $2, 'again', $3, $3, 'repeat'),
		('c_none', $1, 'm9', $2, 'hi', $4, $4, 'no_workflow')`, a.acct, contact, t0.Add(-time.Minute), t0)
	type comment struct {
		ID          string    `json:"id"`
		AccountID   int64     `json:"account_id"`
		MediaID     string    `json:"media_id"`
		WorkflowID  *int64    `json:"workflow_id"`
		RunID       *int64    `json:"run_id"`
		Text        string    `json:"text"`
		CommentedAt time.Time `json:"commented_at"`
		Outcome     string    `json:"outcome"`
		Contact     *struct {
			ID       int64  `json:"id"`
			Username string `json:"username"`
		} `json:"contact"`
	}
	rec := a.call("GET", "/api/comments", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("comments = %d %s", rec.Code, rec.Body)
	}
	all := decodeBody[[]comment](t, rec)
	if len(all) != 3 || all[0].ID != "c_none" || all[0].Outcome != "no_workflow" || all[0].WorkflowID != nil || all[0].RunID != nil ||
		all[1].ID != "c_rep" || all[1].Outcome != "repeat" || all[1].WorkflowID == nil || *all[1].WorkflowID != wf ||
		all[2].ID != "c_ann" || all[2].RunID == nil || *all[2].RunID != run || all[2].Contact == nil || all[2].Contact.Username != "ann" ||
		all[2].AccountID != a.acct || all[2].MediaID != "m1" || all[2].Text != "link please" {
		t.Fatalf("comments = %+v", all)
	}
	got := decodeBody[[]comment](t, a.call("GET", "/api/comments?workflow="+itoa(wf), ""))
	if len(got) != 2 || got[0].ID != "c_rep" || got[1].ID != "c_ann" {
		t.Fatalf("workflow comments = %+v", got)
	}
}

func TestRuns_ReplayAndReset_API(t *testing.T) {
	a := newAPIEnv(t)
	wf := a.workflow(t, a.acct, "m1")
	failed, _, _ := a.seedRun(t, wf, "ann", "Failed", "greeting", "private_reply", t0.Add(-time.Hour))
	a.exec(t, `INSERT INTO run_steps (run_id, step, attempt, state, meta_error_code, done_at) VALUES ($1, 'greeting', 1, 'failed', 551, $2)`, failed, t0)
	done, _, _ := a.seedRun(t, wf, "bob", "Done", "link", "send_api", t0.Add(-time.Hour))
	calling, _, _ := a.seedRun(t, wf, "cy", "Calling", "greeting", "private_reply", t0.Add(-time.Hour))

	rec := a.call("POST", "/api/runs/"+itoa(failed)+"/replay", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("replay = %d %s", rec.Code, rec.Body)
	}
	got := decodeBody[struct {
		RunID   int64  `json:"run_id"`
		State   string `json:"state"`
		Step    string `json:"step"`
		Attempt int    `json:"attempt"`
	}](t, rec)
	if got.RunID != failed || got.State != "Queued" || got.Step != "greeting" || got.Attempt != 2 {
		t.Fatalf("replay answer = %+v", got)
	}
	rec = a.call("POST", "/api/runs/"+itoa(done)+"/replay", "")
	if rec.Code != http.StatusConflict || decodeBody[map[string]string](t, rec)["error"] == "" {
		t.Errorf("replay of a Done run = %d %s, want 409 with an error", rec.Code, rec.Body)
	}

	rec = a.call("DELETE", "/api/runs/"+itoa(calling), "")
	if rec.Code != http.StatusConflict || rec.Body.String() != "{\"error\":\"a message is being sent right now, try again in a minute\"}\n" {
		t.Errorf("reset while Calling = %d %s, want 409", rec.Code, rec.Body)
	}
	if rec := a.call("DELETE", "/api/runs/"+itoa(done), ""); rec.Code != http.StatusNoContent {
		t.Errorf("reset = %d %s, want 204", rec.Code, rec.Body)
	}
	if n := a.count(t, `SELECT count(*) FROM runs WHERE id = $1`, done); n != 0 {
		t.Errorf("run still there after reset")
	}
	if rec := a.call("DELETE", "/api/runs/"+itoa(done), ""); rec.Code != http.StatusNotFound {
		t.Errorf("second reset = %d, want 404", rec.Code)
	}
}

type queueRow struct {
	AccountID           int64      `json:"account_id"`
	Username            string     `json:"username"`
	Backlog             int        `json:"backlog"`
	EstimatedWaitS      int64      `json:"estimated_wait_s"`
	GreetingRatePerHour float64    `json:"greeting_rate_per_hour"`
	CeilingPerHour      float64    `json:"ceiling_per_hour"`
	LastThrottleAt      *time.Time `json:"last_throttle_at"`
	SentLastHour        int        `json:"sent_last_hour"`
	TokenExpiresAt      *time.Time `json:"token_expires_at"`
	WebhookOK           bool       `json:"webhook_ok"`
	PausedUntil         *time.Time `json:"paused_until"`
	DMFallbackSuggested bool       `json:"dm_fallback_suggested"`
}

func (a *aenv) queues(t *testing.T) []queueRow {
	t.Helper()
	rec := a.call("GET", "/api/queues", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("queues = %d %s", rec.Code, rec.Body)
	}
	return decodeBody[[]queueRow](t, rec)
}

func TestQueues(t *testing.T) {
	a := newAPIEnv(t)
	wf := a.workflow(t, a.acct, "m1")
	r1, _, _ := a.seedRun(t, wf, "ann", "Queued", "greeting", "private_reply", t0.Add(-3*time.Minute))
	a.seedRun(t, wf, "bob", "Queued", "greeting", "private_reply", t0.Add(-2*time.Minute))
	a.seedRun(t, wf, "cy", "Held", "greeting", "private_reply", t0.Add(-time.Minute))
	a.seedRun(t, wf, "dee", "Queued", "link", "send_api", t0)
	a.seedRun(t, wf, "eve", "Waiting", "greeting", "private_reply", t0)
	a.exec(t, `INSERT INTO run_steps (run_id, step, attempt, state, done_at) VALUES
		($1, 'greeting', 1, 'sent', $2), ($1, 'link', 1, 'sent', $3), ($1, 'follow_check', 1, 'failed', $2), ($1, 'follow_ask', 1, 'sent', $4),
		($1, 'follow_check', 2, 'sent', $2), ($1, 'delivery_check', 1, 'sent', $2)`, // reads, not sends
		r1, t0.Add(-30*time.Minute), t0.Add(-59*time.Minute), t0.Add(-2*time.Hour))
	a.exec(t, `INSERT INTO run_events (run_id, step, attempt, kind, code, at) VALUES
		($1, 'greeting', 1, 'throttle', 4, $2), ($1, 'greeting', 1, 'throttle', 4, $3), ($1, 'link', 1, 'throttle', 4, $4), ($1, 'greeting', 1, 'retry', 1, $4)`,
		r1, t0.Add(-3*time.Hour), t0.Add(-2*time.Hour), t0.Add(-time.Hour))
	a.exec(t, `UPDATE rate_buckets SET paused_until = $2 WHERE ig_account_id = $1 AND limit_kind = 'all'`, a.acct, t0.Add(time.Hour))
	// Another workspace's account is not listed.
	other := a.otherWorkspace(t)
	a.exec(t, `INSERT INTO ig_accounts (workspace_id, ig_user_id) VALUES ($1, 'other-ig')`, other)

	q := a.queues(t)
	if len(q) != 1 {
		t.Fatalf("queues = %+v, want this workspace's account only", q)
	}
	g := q[0]
	if g.AccountID != a.acct || g.Username != igProfile || g.Backlog != 4 || g.EstimatedWaitS != 3*18 ||
		g.GreetingRatePerHour != 200 || g.CeilingPerHour != 750 || g.SentLastHour != 2 ||
		g.LastThrottleAt == nil || !g.LastThrottleAt.Equal(t0.Add(-2*time.Hour)) ||
		g.TokenExpiresAt == nil || !g.TokenExpiresAt.Equal(t0.Add(60*24*time.Hour)) || !g.WebhookOK ||
		g.PausedUntil == nil || !g.PausedUntil.Equal(t0.Add(time.Hour)) || g.DMFallbackSuggested {
		t.Fatalf("queue = %+v", g)
	}

	// 2,500 greetings in line at the 100/h floor: 36 s each, 25 h → the DM
	// fallback is suggested. At exactly 24 h (2,400) it is not.
	a.exec(t, `UPDATE rate_buckets SET rate = 100, paused_until = NULL WHERE ig_account_id = $1`, a.acct)
	a.exec(t, `WITH c AS (INSERT INTO contacts (ig_account_id, ig_user_id) SELECT $1, 'bulk' || g FROM generate_series(1, 2397) g RETURNING id)
		INSERT INTO runs (workflow_id, steps, ig_account_id, contact_id, origin, state, step, limit_kind, created_at, due_at)
		SELECT $2, '[]', $1, id, 'comment', 'Queued', 'greeting', 'private_reply', $3, $3 FROM c`, a.acct, wf, t0)
	a.clk.Advance(3 * time.Hour) // last_subscribed_ok is now 3 h old
	g = a.queues(t)[0]
	if g.Backlog != 2401 || g.EstimatedWaitS != 2400*36 || g.DMFallbackSuggested || g.WebhookOK || g.PausedUntil != nil {
		t.Fatalf("at 24 h: %+v", g)
	}
	a.exec(t, `WITH c AS (INSERT INTO contacts (ig_account_id, ig_user_id) SELECT $1, 'more' || g FROM generate_series(1, 100) g RETURNING id)
		INSERT INTO runs (workflow_id, steps, ig_account_id, contact_id, origin, state, step, limit_kind, created_at, due_at)
		SELECT $2, '[]', $1, id, 'comment', 'Held', 'greeting', 'private_reply', $3, $3 FROM c`, a.acct, wf, t0)
	g = a.queues(t)[0]
	if g.Backlog != 2501 || g.EstimatedWaitS != 25*3600 || !g.DMFallbackSuggested || g.SentLastHour != 0 {
		t.Fatalf("at 25 h: %+v", g)
	}
}

func TestRunsAPI_SessionAndCSRF(t *testing.T) {
	a := newAPIEnv(t)
	wf := a.workflow(t, a.acct, "m1")
	run, _, _ := a.seedRun(t, wf, "ann", "Failed", "greeting", "private_reply", t0)
	for _, c := range []struct{ method, path string }{
		{"POST", "/api/runs/" + itoa(run) + "/replay"},
		{"DELETE", "/api/runs/" + itoa(run)},
	} {
		r := httptest.NewRequest(c.method, c.path, nil)
		r.AddCookie(a.sess)
		if rec := a.do(r); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s without CSRF = %d, want 403", c.method, c.path, rec.Code)
		}
	}
	for _, p := range []string{"/api/runs", "/api/comments", "/api/queues"} {
		if rec := a.do(httptest.NewRequest("GET", p, nil)); rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s without a session = %d, want 401", p, rec.Code)
		}
	}
	if n := a.count(t, `SELECT count(*) FROM runs WHERE id = $1 AND state = 'Failed' AND attempt = 1`, run); n != 1 {
		t.Error("run changed")
	}
}
