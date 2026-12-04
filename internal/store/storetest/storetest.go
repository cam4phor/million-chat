// Package storetest gives tests their own Postgres database: empty (FreshDB)
// or migrated, copied from a template built once per schema (MigratedDB).
package storetest

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/million-chat/mc/internal/store"
)

const defaultURL = "postgres://mc:mc@localhost:54329/mc?sslmode=disable"

// BaseURL is TEST_DATABASE_URL, or the compose.dev.yaml database.
func BaseURL() string {
	if u := os.Getenv("TEST_DATABASE_URL"); u != "" {
		return u
	}
	return defaultURL
}

// WithDatabase swaps the database name in the base URL.
func WithDatabase(name string) string {
	u, q := BaseURL(), ""
	if i := strings.Index(u, "?"); i >= 0 {
		u, q = u[:i], u[i:]
	}
	return u[:strings.LastIndex(u, "/")+1] + name + q
}

// FreshDB creates an empty, uniquely named database and drops it in t.Cleanup.
func FreshDB(t testing.TB) *pgxpool.Pool {
	t.Helper()
	return createDB(t, "")
}

// MigratedDB creates a database copied from the migrated template.
func MigratedDB(t testing.TB) *pgxpool.Pool {
	t.Helper()
	tmplOnce.Do(func() { tmplName, tmplErr = buildTemplate() })
	if tmplErr != nil {
		t.Fatalf("storetest: template: %v", tmplErr)
	}
	return createDB(t, tmplName)
}

var (
	tmplOnce sync.Once
	tmplName string
	tmplErr  error
)

// buildTemplate makes mc_tmpl_<schema hash> if no process has made it yet.
// It is built under another name and renamed, so a half-built template is
// never used; an advisory lock serialises parallel test processes.
func buildTemplate() (string, error) {
	ctx := context.Background()
	hash, err := store.SchemaHash()
	if err != nil {
		return "", err
	}
	name := "mc_tmpl_" + hash[:16]
	admin, err := pgx.Connect(ctx, BaseURL())
	if err != nil {
		return "", err
	}
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, `SELECT pg_advisory_lock(hashtext('mc_storetest_template'))`); err != nil {
		return "", err
	}
	defer admin.Exec(ctx, `SELECT pg_advisory_unlock(hashtext('mc_storetest_template'))`)

	var exists bool
	if err := admin.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, name).Scan(&exists); err != nil {
		return "", err
	}
	if exists {
		return name, nil
	}
	building := name + "_building"
	if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+building+" WITH (FORCE)"); err != nil {
		return "", err
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+building); err != nil {
		return "", err
	}
	pool, err := store.Open(ctx, WithDatabase(building))
	if err != nil {
		return "", err
	}
	err = store.Migrate(ctx, pool)
	pool.Close()
	if err != nil {
		return "", err
	}
	if _, err := admin.Exec(ctx, "ALTER DATABASE "+building+" RENAME TO "+name); err != nil {
		return "", err
	}
	return name, nil
}

func createDB(t testing.TB, template string) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, BaseURL())
	if err != nil {
		t.Fatalf("storetest: connect base database: %v", err)
	}
	defer admin.Close(ctx)

	name := fmt.Sprintf("mc_test_%d_%d", time.Now().UnixNano(), rand.IntN(1_000_000))
	sql := "CREATE DATABASE " + name
	if template != "" {
		sql += " TEMPLATE " + template
	}
	// Copying a template fails with 55006 while another session is connected
	// to it (another process's CREATE DATABASE); retry briefly.
	for i := 0; ; i++ {
		_, err = admin.Exec(ctx, sql)
		var pe *pgconn.PgError
		if err == nil || i == 50 || !errors.As(err, &pe) || pe.Code != "55006" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("storetest: %s: %v", sql, err)
	}

	pool, err := store.Open(ctx, WithDatabase(name))
	if err != nil {
		t.Fatalf("storetest: open %s: %v", name, err)
	}
	t.Cleanup(func() {
		pool.Close()
		c, err := pgx.Connect(context.Background(), BaseURL())
		if err != nil {
			t.Errorf("storetest: cleanup connect: %v", err)
			return
		}
		defer c.Close(context.Background())
		if _, err := c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("storetest: drop %s: %v", name, err)
		}
	})
	return pool
}
