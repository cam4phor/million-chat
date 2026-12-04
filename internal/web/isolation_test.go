package web_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestIsolation_EveryRoute (Review Focus 2, design §9.5): workspace A's
// session given workspace B's ids gets 404 "not found" on every /api route
// that takes an id, and B's rows are byte-for-byte unchanged afterwards. The
// list routes without an id never show B's rows.
func TestIsolation_EveryRoute(t *testing.T) {
	a := newAPIEnv(t) // workspace A, signed in, with its own account
	ctx := context.Background()
	wsB := a.otherWorkspace(t)
	var acctB int64
	if err := a.pool.QueryRow(ctx, `INSERT INTO ig_accounts (workspace_id, ig_user_id, username, token_enc, status, last_subscribed_ok)
		VALUES ($1, 'b-ig', 'b_shop', '\x01', 'active', $2) RETURNING id`, wsB, t0).Scan(&acctB); err != nil {
		t.Fatal(err)
	}
	a.exec(t, `INSERT INTO rate_buckets (ig_account_id, limit_kind, rate, ceiling, next_slot)
		SELECT $1, k, 200, 750, $2 FROM unnest(ARRAY['private_reply', 'send_api', 'all']) k`, acctB, t0)
	wfB := a.workflow(t, acctB, "b-reel")
	failedB, contactB, _ := a.seedRun(t, wfB, "b-fan", "Failed", "greeting", "private_reply", t0.Add(-time.Hour))
	a.exec(t, `INSERT INTO run_steps (run_id, step, attempt, state, meta_error_code, done_at) VALUES ($1, 'greeting', 1, 'failed', 551, $2)`, failedB, t0)
	waitingB, _, _ := a.seedRun(t, wfB, "b-fan2", "Waiting", "greeting", "private_reply", t0.Add(-time.Hour))
	before := snapshot(t, a, wsB)

	w, r, idB := itoa(wfB), itoa(failedB), itoa(acctB)
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/api/accounts/" + idB + "/reels", ""},
		{"POST", "/api/accounts/" + idB + "/disconnect", ""},
		{"POST", "/api/workflows", `{"account_id":` + idB + `,"media_id":"new-reel"}`},
		{"GET", "/api/workflows/" + w, ""},
		{"PUT", "/api/workflows/" + w, `{"draft_steps":[],"keywords":[],"dm_keyword":""}`},
		{"POST", "/api/workflows/" + w + "/publish", ""},
		{"POST", "/api/workflows/" + w + "/pause", ""},
		{"POST", "/api/workflows/" + w + "/resume", ""},
		{"POST", "/api/workflows/" + w + "/unpublish", ""},
		{"GET", "/api/runs?workflow=" + w, ""},
		{"GET", "/api/runs?contact=" + itoa(contactB), ""},
		{"POST", "/api/runs/" + r + "/replay", ""},
		{"DELETE", "/api/runs/" + r, ""},
		{"DELETE", "/api/runs/" + itoa(waitingB), ""},
		{"GET", "/api/comments?workflow=" + w, ""},
	} {
		rec := a.call(c.method, c.path, c.body)
		if rec.Code != http.StatusNotFound || rec.Body.String() != "{\"error\":\"not found\"}\n" {
			t.Errorf("%s %s = %d %s, want 404 not found", c.method, c.path, rec.Code, rec.Body)
		}
	}
	if after := snapshot(t, a, wsB); after != before {
		t.Errorf("workspace B's rows changed:\nbefore %s\nafter  %s", before, after)
	}

	// The same routes with A's own ids are served: the 404s above came from
	// the workspace check, not from a missing route.
	wfA := a.workflow(t, a.acct, "a-reel")
	failedA, contactA, _ := a.seedRun(t, wfA, "a-fan", "Failed", "greeting", "private_reply", t0.Add(-time.Hour))
	a.exec(t, `INSERT INTO run_steps (run_id, step, attempt, state, meta_error_code, done_at) VALUES ($1, 'greeting', 1, 'failed', 551, $2)`, failedA, t0)
	for _, c := range []struct {
		method, path string
		want         int
	}{
		{"GET", "/api/workflows/" + itoa(wfA), http.StatusOK},
		{"GET", "/api/runs?workflow=" + itoa(wfA), http.StatusOK},
		{"GET", "/api/runs?contact=" + itoa(contactA), http.StatusOK},
		{"GET", "/api/comments?workflow=" + itoa(wfA), http.StatusOK},
		{"POST", "/api/runs/" + itoa(failedA) + "/replay", http.StatusOK},
		{"DELETE", "/api/runs/" + itoa(failedA), http.StatusNoContent},
	} {
		if rec := a.call(c.method, c.path, ""); rec.Code != c.want {
			t.Errorf("own %s %s = %d %s, want %d", c.method, c.path, rec.Code, rec.Body, c.want)
		}
	}

	// Lists without an id show only A's rows.
	for _, p := range []string{"/api/accounts", "/api/runs", "/api/comments", "/api/queues"} {
		rec := a.call("GET", p, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", p, rec.Code, rec.Body)
		}
		for _, leak := range []string{"b_shop", "b-ig", "b-fan", "b-reel"} {
			if strings.Contains(rec.Body.String(), leak) {
				t.Errorf("GET %s shows workspace B's %q: %s", p, leak, rec.Body)
			}
		}
	}
}

// snapshot is every row workspace B owns, as one JSON text.
func snapshot(t *testing.T, a *aenv, ws int64) string {
	t.Helper()
	var s string
	err := a.pool.QueryRow(context.Background(), `
		WITH acct AS (SELECT id FROM ig_accounts WHERE workspace_id = $1)
		SELECT jsonb_build_array(
			(SELECT jsonb_agg(to_jsonb(x) ORDER BY x.id) FROM ig_accounts x WHERE x.workspace_id = $1),
			(SELECT jsonb_agg(to_jsonb(x) ORDER BY x.limit_kind) FROM rate_buckets x WHERE x.ig_account_id IN (SELECT id FROM acct)),
			(SELECT jsonb_agg(to_jsonb(x) ORDER BY x.id) FROM workflows x WHERE x.ig_account_id IN (SELECT id FROM acct)),
			(SELECT jsonb_agg(to_jsonb(x) ORDER BY x.id) FROM contacts x WHERE x.ig_account_id IN (SELECT id FROM acct)),
			(SELECT jsonb_agg(to_jsonb(x) ORDER BY x.comment_id) FROM comments x WHERE x.ig_account_id IN (SELECT id FROM acct)),
			(SELECT jsonb_agg(to_jsonb(x) ORDER BY x.id) FROM runs x WHERE x.ig_account_id IN (SELECT id FROM acct)),
			(SELECT jsonb_agg(to_jsonb(x) ORDER BY x.run_id, x.step, x.attempt) FROM run_steps x
				WHERE x.run_id IN (SELECT id FROM runs WHERE ig_account_id IN (SELECT id FROM acct))))::text`, ws).Scan(&s)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
