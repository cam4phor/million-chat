package store_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/secret"
	"github.com/million-chat/mc/internal/store"
	"github.com/million-chat/mc/internal/store/storetest"
)

func tokenAcct(t *testing.T, ctx context.Context, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) int64 {
	t.Helper()
	var acct int64
	if err := pool.QueryRow(ctx, `
		WITH u AS (INSERT INTO users (email) VALUES ('t@example.test') RETURNING id),
		     ws AS (INSERT INTO workspaces (owner_id) SELECT id FROM u RETURNING id)
		INSERT INTO ig_accounts (workspace_id, ig_user_id, status) SELECT id, 'x', 'active' FROM ws RETURNING id`).Scan(&acct); err != nil {
		t.Fatal(err)
	}
	return acct
}

func TestSaveLoadToken_RoundTrip(t *testing.T) {
	ctx := context.Background()
	pool := storetest.MigratedDB(t)
	acct := tokenAcct(t, ctx, pool)
	box, _ := secret.NewBox(bytes.Repeat([]byte{1}, 32))
	exp := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := store.InTx(ctx, pool, func(tx pgx.Tx) error { return store.SaveToken(ctx, tx, box, acct, "tok-123", exp) }); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err := pool.QueryRow(ctx, `SELECT token_enc FROM ig_accounts WHERE id=$1`, acct).Scan(&raw); err != nil || bytes.Contains(raw, []byte("tok-123")) {
		t.Fatalf("stored bytes not encrypted: %v", err)
	}
	tok, gotExp, err := store.LoadToken(ctx, pool, box, acct, time.Now())
	if err != nil || tok != "tok-123" || !gotExp.Equal(exp) {
		t.Fatalf("LoadToken = %q, %v, %v", tok, gotExp, err)
	}
}

func TestLoadToken_NoToken(t *testing.T) {
	ctx := context.Background()
	pool := storetest.MigratedDB(t)
	acct := tokenAcct(t, ctx, pool)
	box, _ := secret.NewBox(bytes.Repeat([]byte{1}, 32))
	_, _, err := store.LoadToken(ctx, pool, box, acct, time.Now())
	if !errors.Is(err, store.ErrNoToken) || errors.Is(err, store.ErrTokenUnreadable) {
		t.Fatalf("err = %v, want ErrNoToken", err)
	}
	var status string
	if err := pool.QueryRow(ctx, `SELECT status FROM ig_accounts WHERE id=$1`, acct).Scan(&status); err != nil || status != "active" {
		t.Fatalf("status = %q, %v; want unchanged", status, err)
	}
}

// Review Focus 3: a token that cannot be decrypted flags the account and
// pauses its `all` bucket, in one transaction, without leaking secrets.
func TestLoadToken_WrongKey(t *testing.T) {
	ctx := context.Background()
	pool := storetest.MigratedDB(t)
	acct := tokenAcct(t, ctx, pool)
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	if err := store.InTx(ctx, pool, func(tx pgx.Tx) error { return store.CreateBuckets(ctx, tx, acct, now) }); err != nil {
		t.Fatal(err)
	}
	keyA, keyB := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	boxA, _ := secret.NewBox(keyA)
	boxB, _ := secret.NewBox(keyB)
	if err := store.InTx(ctx, pool, func(tx pgx.Tx) error {
		return store.SaveToken(ctx, tx, boxA, acct, "super-secret-token", now.Add(time.Hour))
	}); err != nil {
		t.Fatal(err)
	}
	_, _, err := store.LoadToken(ctx, pool, boxB, acct, now)
	if !errors.Is(err, store.ErrTokenUnreadable) {
		t.Fatalf("err = %v, want ErrTokenUnreadable", err)
	}
	var raw []byte
	_ = pool.QueryRow(ctx, `SELECT token_enc FROM ig_accounts WHERE id=$1`, acct).Scan(&raw)
	for _, s := range []string{"super-secret-token", string(keyA), string(keyB), string(raw)} {
		if strings.Contains(err.Error(), s) {
			t.Errorf("error leaks secret material: %v", err)
		}
	}
	var status string
	var paused time.Time
	if err := pool.QueryRow(ctx, `SELECT a.status, b.paused_until FROM ig_accounts a JOIN rate_buckets b
		ON b.ig_account_id = a.id AND b.limit_kind = 'all' WHERE a.id=$1`, acct).Scan(&status, &paused); err != nil {
		t.Fatal(err)
	}
	if status != "token_unreadable" || !paused.Equal(now.Add(engine.AccountPauseUntilReconnect)) {
		t.Fatalf("status %q paused_until %v, want token_unreadable / %v", status, paused, now.Add(engine.AccountPauseUntilReconnect))
	}

	// Raise only: an earlier now must not lower the pause.
	if _, _, err := store.LoadToken(ctx, pool, boxB, acct, now.Add(-time.Hour)); !errors.Is(err, store.ErrTokenUnreadable) {
		t.Fatal(err)
	}
	var again time.Time
	if err := pool.QueryRow(ctx, `SELECT paused_until FROM rate_buckets WHERE ig_account_id=$1 AND limit_kind='all'`, acct).Scan(&again); err != nil || !again.Equal(paused) {
		t.Fatalf("paused_until lowered to %v (was %v), %v", again, paused, err)
	}
}
