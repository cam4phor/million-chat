package store_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/million-chat/mc/internal/store"
)

const defaultTestURL = "postgres://mc:mc@localhost:54329/mc?sslmode=disable"

func baseURL() string {
	if u := os.Getenv("TEST_DATABASE_URL"); u != "" {
		return u
	}
	return defaultTestURL
}

// newTestPool creates a uniquely named database from the base connection,
// opens a pool on it, and drops both in t.Cleanup.
func newTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, baseURL())
	if err != nil {
		t.Fatalf("connect base database: %v", err)
	}
	defer admin.Close(ctx)

	name := fmt.Sprintf("mc_test_%d_%d", time.Now().UnixNano(), rand.Intn(1_000_000))
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create database: %v", err)
	}

	pool, err := store.Open(ctx, withDatabase(name))
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		c, err := pgx.Connect(context.Background(), baseURL())
		if err != nil {
			t.Errorf("cleanup connect: %v", err)
			return
		}
		defer c.Close(context.Background())
		if _, err := c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop database: %v", err)
		}
	})
	return pool
}

// withDatabase swaps the database name in the base URL.
func withDatabase(name string) string {
	u := baseURL()
	q := ""
	if i := strings.Index(u, "?"); i >= 0 {
		q = u[i:]
		u = u[:i]
	}
	return u[:strings.LastIndex(u, "/")+1] + name + q
}

func mustExec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func isUniqueViolation(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23505"
}

func TestMigrate_CreatesSchema(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)

	for i := 0; i < 2; i++ {
		if err := store.Migrate(ctx, pool); err != nil {
			t.Fatalf("Migrate run %d: %v", i+1, err)
		}
	}

	tables := []string{"users", "workspaces", "ig_accounts", "workflows", "contacts", "comments",
		"runs", "run_steps", "message_dedup", "rate_buckets", "dead_letters", "river_job"}
	for _, tb := range tables {
		var ok bool
		err := pool.QueryRow(ctx, `SELECT to_regclass('public.'||$1) IS NOT NULL`, tb).Scan(&ok)
		if err != nil || !ok {
			t.Errorf("table %s missing (err=%v)", tb, err)
		}
	}

	mustExec(t, pool, `INSERT INTO users (email) VALUES ('a@example.com')`)
	mustExec(t, pool, `INSERT INTO workspaces (owner_id) VALUES (1)`)
	mustExec(t, pool, `INSERT INTO ig_accounts (workspace_id, ig_user_id) VALUES (1, 'ig1')`)

	uniq := []struct {
		name  string
		setup []string
		ins   string
	}{
		{"workflows", nil,
			`INSERT INTO workflows (ig_account_id, media_id) VALUES (1, 'm1')`},
		{"contacts", nil,
			`INSERT INTO contacts (ig_account_id, ig_user_id) VALUES (1, 'u1')`},
		{"runs",
			[]string{`INSERT INTO runs (workflow_id, contact_id, ig_account_id, origin, state, step, limit_kind, created_at, due_at)
				VALUES (1, 1, 1, 'comment', 'Queued', 'greeting', 'private_reply', now(), now())`},
			`INSERT INTO runs (workflow_id, contact_id, ig_account_id, origin, state, step, limit_kind, created_at, due_at)
				VALUES (1, 1, 1, 'comment', 'Queued', 'greeting', 'private_reply', now(), now())`},
		{"run_steps",
			[]string{`INSERT INTO run_steps (run_id, step, attempt, state, done_at) VALUES (1, 'greeting', 1, 'sent', now())`},
			`INSERT INTO run_steps (run_id, step, attempt, state, done_at) VALUES (1, 'greeting', 1, 'sent', now())`},
	}
	for _, u := range uniq {
		// Parent rows each table needs come from earlier cases; run in order.
		if u.name == "workflows" || u.name == "contacts" {
			mustExec(t, pool, u.ins)
		}
		for _, s := range u.setup {
			mustExec(t, pool, s)
		}
		_, err := pool.Exec(ctx, u.ins)
		if !isUniqueViolation(err) {
			t.Errorf("%s: want unique violation 23505, got %v", u.name, err)
		}
	}

	var def string
	err := pool.QueryRow(ctx, `SELECT indexdef FROM pg_indexes
		WHERE tablename = 'runs' AND indexdef ILIKE '%(ig_account_id, limit_kind, created_at)%'
		AND indexdef ILIKE '%WHERE%state%Queued%'`).Scan(&def)
	if err != nil {
		t.Errorf("partial index on runs missing: %v", err)
	}
}

func TestMigrate_DeletingContactRemovesItsData(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	mustExec(t, pool, `INSERT INTO users (email) VALUES ('a@example.com')`)
	mustExec(t, pool, `INSERT INTO workspaces (owner_id) VALUES (1)`)
	mustExec(t, pool, `INSERT INTO ig_accounts (workspace_id, ig_user_id) VALUES (1, 'ig1')`)
	mustExec(t, pool, `INSERT INTO workflows (ig_account_id, media_id) VALUES (1, 'm1')`)
	mustExec(t, pool, `INSERT INTO contacts (ig_account_id, ig_user_id) VALUES (1, 'u1')`)
	mustExec(t, pool, `INSERT INTO comments (comment_id, ig_account_id, media_id, contact_id, text, commented_at, received_at)
		VALUES ('c1', 1, 'm1', 1, 'LINK', now(), now())`)
	mustExec(t, pool, `INSERT INTO runs (workflow_id, comment_id, contact_id, ig_account_id, origin, state, step, limit_kind, created_at, due_at)
		VALUES (1, 'c1', 1, 1, 'comment', 'Queued', 'greeting', 'private_reply', now(), now())`)
	mustExec(t, pool, `INSERT INTO run_steps (run_id, step, attempt, state, done_at) VALUES (1, 'greeting', 1, 'sent', now())`)

	mustExec(t, pool, `DELETE FROM contacts WHERE id = 1`)

	for _, tb := range []string{"comments", "runs", "run_steps"} {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM `+tb).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s rows after contact delete = %d (err=%v), want 0", tb, n, err)
		}
	}
}
