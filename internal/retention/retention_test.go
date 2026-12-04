package retention_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/limits"
	"github.com/million-chat/mc/internal/retention"
	"github.com/million-chat/mc/internal/store/storetest"
)

var start = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

type env struct {
	t    *testing.T
	ctx  context.Context
	pool *pgxpool.Pool
	clk  *clock.Fake
	lim  limits.Retention
	acct int64
	wf   int64
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, ctx: t.Context(), pool: storetest.MigratedDB(t), clk: clock.NewFake(start), lim: limits.Default().Retention}
	if err := e.pool.QueryRow(e.ctx, `
		WITH u AS (INSERT INTO users (email) VALUES ('r@example.test') RETURNING id),
		     ws AS (INSERT INTO workspaces (owner_id) SELECT id FROM u RETURNING id)
		INSERT INTO ig_accounts (workspace_id, ig_user_id) SELECT id, 'acct' FROM ws RETURNING id`).Scan(&e.acct); err != nil {
		t.Fatal(err)
	}
	if err := e.pool.QueryRow(e.ctx, `INSERT INTO workflows (ig_account_id, media_id) VALUES ($1, 'media') RETURNING id`, e.acct).Scan(&e.wf); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(e.ctx, sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
}

func (e *env) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(e.ctx, sql, args...).Scan(&n); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func (e *env) run() retention.Counts {
	e.t.Helper()
	c, err := retention.Run(e.ctx, e.pool, e.clk, e.lim)
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}

func (e *env) contact(user string, lastRun *time.Time) int64 {
	e.t.Helper()
	var id int64
	if err := e.pool.QueryRow(e.ctx, `INSERT INTO contacts (ig_account_id, ig_user_id, last_run_at) VALUES ($1, $2, $3) RETURNING id`,
		e.acct, user, lastRun).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) runRow(contact int64, state string, createdAt time.Time, comment *string) int64 {
	e.t.Helper()
	var id int64
	if err := e.pool.QueryRow(e.ctx, `INSERT INTO runs (workflow_id, comment_id, ig_account_id, contact_id, origin, state, step,
		limit_kind, created_at, due_at) VALUES ($1, $2, $3, $4, 'comment', $5, 'greeting', 'private_reply', $6, $6) RETURNING id`,
		e.wf, comment, e.acct, contact, state, createdAt).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) comment(id string, receivedAt time.Time, payload string) {
	e.t.Helper()
	e.exec(`INSERT INTO comments (comment_id, ig_account_id, media_id, commented_at, received_at, payload)
		VALUES ($1, $2, 'media', $3, $3, $4::jsonb)`, id, e.acct, receivedAt, payload)
}

// older is one second beyond age before the clock; younger one second inside.
func (e *env) older(age time.Duration) time.Time   { return e.clk.Now().Add(-age - time.Second) }
func (e *env) younger(age time.Duration) time.Time { return e.clk.Now().Add(-age + time.Second) }

func strPtr(s string) *string { return &s }

func TestRetention_Table(t *testing.T) {
	type rule struct {
		name string
		seed func(e *env, k string, at time.Time) // one row tagged k, aged at
		age  func(l limits.Retention) time.Duration
		sql  string // counts the rows tagged $1
	}
	session := func(e *env, id string, created, lastSeen time.Time) {
		e.exec(`INSERT INTO sessions (id, user_id, workspace_id, csrf, created_at, last_seen_at)
			SELECT $1, u.id, w.id, 'c', $2, $3 FROM users u, workspaces w LIMIT 1`, id, created, lastSeen)
	}
	rules := []rule{
		{"message_dedup",
			func(e *env, k string, at time.Time) {
				e.exec(`INSERT INTO message_dedup (mid, seen_at) VALUES ($1, $2)`, k, at)
			},
			func(l limits.Retention) time.Duration { return l.MessageDedup },
			`SELECT count(*) FROM message_dedup WHERE mid = $1`},
		{"dead_letters",
			func(e *env, k string, at time.Time) {
				e.exec(`INSERT INTO dead_letters (payload, error, received_at) VALUES ('{}', $1, $2)`, k, at)
			},
			func(l limits.Retention) time.Duration { return l.DeadLetters },
			`SELECT count(*) FROM dead_letters WHERE error = $1`},
		{"login_failures",
			func(e *env, k string, at time.Time) {
				e.exec(`INSERT INTO login_failures (key, at) VALUES ($1, $2)`, k, at)
			},
			func(l limits.Retention) time.Duration { return l.LoginFailures },
			`SELECT count(*) FROM login_failures WHERE key = $1`},
		{"oauth_states",
			func(e *env, k string, at time.Time) {
				session(e, "s-"+k, e.clk.Now(), e.clk.Now())
				e.exec(`INSERT INTO oauth_states (state, session_id, created_at) VALUES ($1, $2, $3)`, k, "s-"+k, at)
			},
			func(l limits.Retention) time.Duration { return l.OAuthStates },
			`SELECT count(*) FROM oauth_states WHERE state = $1`},
		{"sessions_idle",
			func(e *env, k string, at time.Time) { session(e, k, e.clk.Now().Add(-365*24*time.Hour), at) },
			func(l limits.Retention) time.Duration { return l.SessionsIdle },
			`SELECT count(*) FROM sessions WHERE id = $1`},
		{"comments",
			func(e *env, k string, at time.Time) { e.comment(k, at, `{"a":1}`) },
			func(l limits.Retention) time.Duration { return l.Comments },
			`SELECT count(*) FROM comments WHERE comment_id = $1`},
		{"runs",
			func(e *env, k string, at time.Time) {
				// The contact is kept alive by a recent last_run_at, so only the run's age is tested.
				now := e.clk.Now()
				e.runRow(e.contact(k, &now), "Done", at, nil)
			},
			func(l limits.Retention) time.Duration { return l.Runs },
			`SELECT count(*) FROM runs r JOIN contacts c ON c.id = r.contact_id WHERE c.ig_user_id = $1`},
		{"run_events of a kept run",
			func(e *env, k string, at time.Time) {
				id := e.runRow(e.contact("ev-"+k, nil), "Waiting", e.clk.Now(), nil)
				e.exec(`INSERT INTO run_events (run_id, step, attempt, kind, at) VALUES ($1, $2, 1, 'retry', $3)`, id, k, at)
			},
			func(l limits.Retention) time.Duration { return l.RunEvents },
			`SELECT count(*) FROM run_events WHERE step = $1`},
		{"contacts",
			func(e *env, k string, at time.Time) { e.contact(k, &at) },
			func(l limits.Retention) time.Duration { return l.Contacts },
			`SELECT count(*) FROM contacts WHERE ig_user_id = $1`},
	}
	for _, r := range rules {
		t.Run(r.name, func(t *testing.T) {
			e := newEnv(t)
			age := r.age(e.lim)
			r.seed(e, "old", e.older(age))
			r.seed(e, "new", e.younger(age))
			e.run()
			if n := e.count(r.sql, "old"); n != 0 {
				t.Errorf("row one second older than %v: %d left, want 0", age, n)
			}
			if n := e.count(r.sql, "new"); n != 1 {
				t.Errorf("row one second younger than %v: %d left, want 1", age, n)
			}
		})
	}
}

func TestRetention_RunCascadesToStepsAndEvents(t *testing.T) {
	e := newEnv(t)
	id := e.runRow(e.contact("u", nil), "Failed", e.older(e.lim.Runs), nil)
	e.exec(`INSERT INTO run_steps (run_id, step, attempt, state, done_at) VALUES ($1, 'greeting', 1, 'sent', $2)`, id, start)
	e.exec(`INSERT INTO run_events (run_id, step, attempt, kind, at) VALUES ($1, 'greeting', 1, 'retry', $2)`, id, start)
	got := e.run()
	if got.Runs != 1 || e.count(`SELECT count(*) FROM run_steps`) != 0 || e.count(`SELECT count(*) FROM run_events`) != 0 {
		t.Fatalf("counts %+v; steps and events must go with the run", got)
	}
}

func TestRetention_KeepsLiveRuns(t *testing.T) {
	e := newEnv(t)
	for _, st := range []string{"Queued", "Held", "Dispatched", "Calling", "Waiting"} {
		e.runRow(e.contact("u-"+st, nil), st, e.older(e.lim.Runs+24*time.Hour), nil)
	}
	e.run()
	if n := e.count(`SELECT count(*) FROM runs`); n != 5 {
		t.Fatalf("%d runs left, want all 5 live runs kept", n)
	}
	if n := e.count(`SELECT count(*) FROM contacts`); n != 5 {
		t.Fatalf("%d contacts left; contacts with runs must be kept", n)
	}
}

func TestRetention_KeepsReferencedRows(t *testing.T) {
	e := newEnv(t)
	e.comment("c-live", e.older(e.lim.Comments), `{}`)
	e.runRow(e.contact("u", nil), "Waiting", e.clk.Now(), strPtr("c-live"))
	e.comment("c-free", e.older(e.lim.Comments), `{}`)
	c2 := e.contact("with-comment", nil)
	e.exec(`INSERT INTO comments (comment_id, ig_account_id, media_id, contact_id, commented_at, received_at)
		VALUES ('c-young', $1, 'm', $2, $3, $3)`, e.acct, c2, e.clk.Now())
	e.run()
	if e.count(`SELECT count(*) FROM comments WHERE comment_id = 'c-live'`) != 1 {
		t.Error("comment a run points at was deleted")
	}
	if e.count(`SELECT count(*) FROM comments WHERE comment_id = 'c-free'`) != 0 {
		t.Error("unreferenced old comment was kept")
	}
	if e.count(`SELECT count(*) FROM contacts WHERE ig_user_id = 'with-comment'`) != 1 {
		t.Error("contact with a comment was deleted")
	}
}

func TestRetention_PayloadNulledAfter3Days(t *testing.T) {
	e := newEnv(t)
	e.comment("old", e.older(e.lim.CommentPayload), `{"a":1}`)
	e.comment("new", e.younger(e.lim.CommentPayload), `{"a":1}`)
	got := e.run()
	if e.count(`SELECT count(*) FROM comments WHERE comment_id = 'old' AND payload IS NULL`) != 1 {
		t.Error("old payload not nulled")
	}
	if e.count(`SELECT count(*) FROM comments WHERE comment_id = 'new' AND payload IS NOT NULL`) != 1 {
		t.Error("young payload nulled")
	}
	if got.CommentPayloads != 1 {
		t.Errorf("CommentPayloads = %d, want 1", got.CommentPayloads)
	}
	if again := e.run(); again.CommentPayloads != 0 {
		t.Errorf("second run nulled %d payloads, want 0", again.CommentPayloads)
	}
}

func TestRetention_ContactWithNoLastRun(t *testing.T) {
	e := newEnv(t)
	e.contact("bare", nil)
	// A DM that matched no workflow leaves a contact with only an open window.
	c := e.contact("recent-dm", nil)
	e.exec(`UPDATE contacts SET window_until = $2 WHERE id = $1`, c, e.clk.Now().Add(time.Hour))
	e.run()
	if e.count(`SELECT count(*) FROM contacts WHERE ig_user_id = 'bare'`) != 0 {
		t.Error("contact with no runs, comments or dates was kept")
	}
	if e.count(`SELECT count(*) FROM contacts WHERE ig_user_id = 'recent-dm'`) != 1 {
		t.Error("contact with an open window was deleted")
	}
}

func TestRetention_Batches(t *testing.T) {
	e := newEnv(t)
	e.exec(`INSERT INTO message_dedup (mid, seen_at) SELECT 'm' || g, $1 FROM generate_series(1, 12001) g`, e.older(e.lim.MessageDedup))
	got := e.run()
	if n := e.count(`SELECT count(*) FROM message_dedup`); n != 0 {
		t.Fatalf("%d dedup rows left", n)
	}
	if got.MessageDedup != 12001 || got.Statements["message_dedup"] != 3 {
		t.Fatalf("counts %+v, want 12001 rows in 3 statements", got)
	}
}

// One failing rule must not stop the others: a broken table cannot keep
// personal data past its age (design §4.2, §9.5). The error names the rule.
func TestRetention_ContinuesAfterFailedRule(t *testing.T) {
	e := newEnv(t)
	e.exec(`ALTER TABLE login_failures RENAME TO login_failures_gone`)
	e.exec(`INSERT INTO dead_letters (payload, error, received_at) VALUES ('{}', 'x', $1)`, e.older(e.lim.DeadLetters))
	e.runRow(e.contact("u", nil), "Failed", e.older(e.lim.Runs), nil)

	got, err := retention.Run(e.ctx, e.pool, e.clk, e.lim)
	if err == nil || !strings.Contains(err.Error(), "login_failures") {
		t.Fatalf("err = %v, want an error naming login_failures", err)
	}
	if got.DeadLetters != 1 || got.Runs != 1 || e.count(`SELECT count(*) FROM runs`) != 0 {
		t.Fatalf("counts %+v: rules after the failed one must still run", got)
	}
}
