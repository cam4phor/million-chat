package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/store"
	"github.com/million-chat/mc/internal/store/storetest"
)

// opsEnv is a migrated database with one active account (ig user "acct1"),
// an insert-only River client and a fixed clock.
type opsEnv struct {
	pool *pgxpool.Pool
	riv  *river.Client[pgx.Tx]
	clk  *clock.Fake
	acct int64
}

func newOpsEnv(t *testing.T) *opsEnv {
	t.Helper()
	pool := storetest.MigratedDB(t)
	riv, err := river.NewClient(riverpgxv5.New(pool), &river.Config{})
	if err != nil {
		t.Fatal(err)
	}
	clk := clock.NewFake(time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC))
	var acct int64
	err = pool.QueryRow(context.Background(), `
		WITH u AS (INSERT INTO users (email) VALUES ('ops@example.com') RETURNING id),
		     ws AS (INSERT INTO workspaces (owner_id) SELECT id FROM u RETURNING id)
		INSERT INTO ig_accounts (workspace_id, ig_user_id, status, last_subscribed_ok)
		SELECT id, 'acct1', 'active', $1 FROM ws RETURNING id`, clk.Now()).Scan(&acct)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.InTx(context.Background(), pool, func(tx pgx.Tx) error { return store.CreateBuckets(context.Background(), tx, acct, clk.Now()) }); err != nil {
		t.Fatal(err)
	}
	return &opsEnv{pool: pool, riv: riv, clk: clk, acct: acct}
}

func (e *opsEnv) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func (e *opsEnv) deadLetter(t *testing.T, payload string, age time.Duration) {
	t.Helper()
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO dead_letters (payload, error, received_at) VALUES ($1, 'boom', $2)`,
		payload, e.clk.Now().Add(-age)); err != nil {
		t.Fatal(err)
	}
}

const (
	commentEntry   = `{"id":"acct1","time":1796637600,"changes":[{"field":"comments","value":{"id":"c1","text":"LINK","from":{"id":"u1","username":"ann"},"media":{"id":"m1"}}}]}`
	messagingEntry = `{"id":"acct1","time":1796637600,"messaging":[{"sender":{"id":"u1"},"timestamp":1796637600000,"message":{"mid":"mid1","text":"hi"}}]}`
)

func TestReplayDeadLetters(t *testing.T) {
	e := newOpsEnv(t)
	ctx := context.Background()
	e.deadLetter(t, commentEntry, time.Hour)
	e.deadLetter(t, messagingEntry, 49*time.Hour) // too old: kept
	e.deadLetter(t, `{"id":"nobody","changes":[]}`, time.Hour)

	// The entry for an unknown account fails, so the command reports an error
	// (exit non-zero) after printing its summary, dry run or not.
	var out bytes.Buffer
	if err := replayDeadLetters(ctx, e.pool, e.clk, e.riv, true, &out); err == nil {
		t.Fatal("dry run with a failing entry returned nil, want an error")
	}
	if n := e.count(t, `SELECT count(*) FROM dead_letters`); n != 3 {
		t.Fatalf("dry run left %d dead letters, want 3", n)
	}
	if n := e.count(t, `SELECT count(*) FROM comments`) + e.count(t, `SELECT count(*) FROM river_job WHERE kind = 'route'`); n != 0 {
		t.Fatalf("dry run stored %d rows, want 0", n)
	}
	if !strings.Contains(out.String(), "replayed 1") || !strings.Contains(out.String(), "dry run") {
		t.Errorf("dry-run output = %q", out.String())
	}

	out.Reset()
	if err := replayDeadLetters(ctx, e.pool, e.clk, e.riv, false, &out); err == nil {
		t.Fatal("replay with a failing entry returned nil, want an error")
	}
	if n := e.count(t, `SELECT count(*) FROM comments WHERE comment_id = 'c1'`); n != 1 {
		t.Fatalf("comment stored %d times, want 1", n)
	}
	if n := e.count(t, `SELECT count(*) FROM river_job WHERE kind = 'route'`); n != 1 {
		t.Fatalf("%d route jobs, want 1", n)
	}
	// The comment's dead letter is gone; the 49 h old messaging entry and the
	// entry for an unknown account are kept.
	if n := e.count(t, `SELECT count(*) FROM dead_letters`); n != 2 {
		t.Fatalf("%d dead letters left, want 2", n)
	}
	if n := e.count(t, `SELECT count(*) FROM dead_letters WHERE payload ? 'messaging'`); n != 1 {
		t.Fatal("the 49 h old messaging entry was not kept")
	}
	if n := e.count(t, `SELECT count(*) FROM message_dedup`); n != 0 {
		t.Fatal("the too-old messaging entry was replayed")
	}
	for _, want := range []string{"replayed 1", "skipped 1", "failed 1"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output %q lacks %q", out.String(), want)
		}
	}

	// A messaging entry under 48 h old is replayed.
	e.deadLetter(t, strings.ReplaceAll(messagingEntry, "mid1", "mid2"), 47*time.Hour)
	if err := replayDeadLetters(ctx, e.pool, e.clk, e.riv, false, &out); err == nil {
		t.Fatal("the unknown-account entry still fails, want an error")
	}
	if n := e.count(t, `SELECT count(*) FROM message_dedup WHERE mid = 'mid2'`); n != 1 {
		t.Fatal("a 47 h old messaging entry was not replayed")
	}
}

func TestResubscribeCommand(t *testing.T) {
	e := newOpsEnv(t)
	fake := metafake.New()
	fake.SetSubscribed(e.acct, false)
	e.clk.Advance(2 * time.Hour)
	var out bytes.Buffer
	if err := resubscribe(context.Background(), e.pool, e.clk, fake, e.riv, &out); err != nil {
		t.Fatal(err)
	}
	var subscribes int
	for _, c := range fake.Calls() {
		if c.Kind == metafake.KindSubscribe {
			subscribes++
		}
	}
	if subscribes != 1 {
		t.Fatalf("subscribe calls = %d, want 1", subscribes)
	}
	var ok time.Time
	if err := e.pool.QueryRow(context.Background(), `SELECT last_subscribed_ok FROM ig_accounts WHERE id = $1`, e.acct).Scan(&ok); err != nil || !ok.Equal(e.clk.Now()) {
		t.Fatalf("last_subscribed_ok = %v (%v), want %v", ok, err, e.clk.Now())
	}
}

func TestHealthcheck(t *testing.T) {
	code := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Errorf("path = %s", r.URL.Path)
		}
		w.WriteHeader(code)
	}))
	defer srv.Close()
	if err := healthcheck(srv.URL, 2*time.Second); err != nil {
		t.Errorf("200: %v", err)
	}
	code = http.StatusServiceUnavailable
	if err := healthcheck(srv.URL, 2*time.Second); err == nil {
		t.Error("503: want an error")
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := "http://" + ln.Addr().String()
	ln.Close()
	if err := healthcheck(dead, 2*time.Second); err == nil {
		t.Error("nothing listening: want an error")
	}
	if got := healthURL("0.0.0.0:8081"); got != "http://127.0.0.1:8081" {
		t.Errorf("healthURL = %q", got)
	}
	if got := healthURL(""); got != "http://127.0.0.1:8081" {
		t.Errorf("healthURL default = %q", got)
	}
}
