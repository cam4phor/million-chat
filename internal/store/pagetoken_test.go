package store_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/million-chat/mc/internal/secret"
	"github.com/million-chat/mc/internal/store"
	"github.com/million-chat/mc/internal/store/storetest"
)

func TestPageToken_RoundTripSealedAndClear(t *testing.T) {
	ctx := context.Background()
	pool := storetest.MigratedDB(t)
	acct := tokenAcct(t, ctx, pool)
	box, _ := secret.NewBox(bytes.Repeat([]byte{1}, 32))

	if _, _, err := store.LoadPageToken(ctx, pool, box, acct); !errors.Is(err, store.ErrNoPageToken) {
		t.Fatalf("before save: err = %v, want ErrNoPageToken", err)
	}
	if err := store.SavePageToken(ctx, pool, box, acct, "P1", "My Page", "EAA-page-tok"); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	var name string
	if err := pool.QueryRow(ctx, `SELECT page_token_enc, page_name FROM ig_accounts WHERE id=$1`, acct).Scan(&raw, &name); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("EAA-page-tok")) || name != "My Page" {
		t.Fatalf("stored token not sealed or name %q wrong", name)
	}
	id, tok, err := store.LoadPageToken(ctx, pool, box, acct)
	if err != nil || id != "P1" || tok != "EAA-page-tok" {
		t.Fatalf("LoadPageToken = %q, %q, %v", id, tok, err)
	}
	if err := store.ClearPageToken(ctx, pool, acct); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.LoadPageToken(ctx, pool, box, acct); !errors.Is(err, store.ErrNoPageToken) {
		t.Fatalf("after clear: err = %v", err)
	}
}

func TestPageToken_UnreadableIsClearedNotPaused(t *testing.T) {
	ctx := context.Background()
	pool := storetest.MigratedDB(t)
	acct := tokenAcct(t, ctx, pool)
	box, _ := secret.NewBox(bytes.Repeat([]byte{1}, 32))
	other, _ := secret.NewBox(bytes.Repeat([]byte{2}, 32))
	if err := store.SavePageToken(ctx, pool, other, acct, "P1", "My Page", "tok"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.LoadPageToken(ctx, pool, box, acct); !errors.Is(err, store.ErrNoPageToken) {
		t.Fatalf("err = %v, want ErrNoPageToken", err)
	}
	var n int
	var status string
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE page_token_enc IS NOT NULL OR page_id IS NOT NULL), min(status)
		FROM ig_accounts WHERE id=$1`, acct).Scan(&n, &status); err != nil {
		t.Fatal(err)
	}
	if n != 0 || status != "active" {
		t.Fatalf("page columns left = %d, status = %q; want cleared and still active", n, status)
	}
}
