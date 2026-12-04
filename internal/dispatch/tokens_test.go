package dispatch_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/million-chat/mc/internal/dispatch"
	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/scenario"
	"github.com/million-chat/mc/internal/secret"
	"github.com/million-chat/mc/internal/store"
)

func tokenBox(t *testing.T) *secret.Box {
	t.Helper()
	box, err := secret.NewBox(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return box
}

func giveToken(t *testing.T, w *scenario.World, box *secret.Box, acct int64, token string, exp time.Time) {
	t.Helper()
	err := store.InTx(w.Ctx, w.Pool, func(tx pgx.Tx) error { return store.SaveToken(w.Ctx, tx, box, acct, token, exp) })
	if err != nil {
		t.Fatal(err)
	}
}

func TestRefresh_OnlyExpiringSoon(t *testing.T) {
	w := scenario.New(t)
	box := tokenBox(t)
	now := w.Clock.Now()
	soon, late := w.Account("soon"), w.Account("late")
	giveToken(t, w, box, soon, "old-soon", now.Add(6*24*time.Hour))
	giveToken(t, w, box, late, "old-late", now.Add(30*24*time.Hour))
	newExp := now.Add(60 * 24 * time.Hour)
	w.Meta.SetRefresh(meta.TokenGrant{Token: "new-token", ExpiresAt: newExp})

	if err := dispatch.RefreshTokens(w.Ctx, w.Pool, w.Clock, w.Meta, box); err != nil {
		t.Fatal(err)
	}
	calls := kinds(w, metafake.KindRefreshToken)
	if len(calls) != 1 || calls[0].Token != "old-soon" {
		t.Fatalf("refresh calls = %+v, want one for old-soon", calls)
	}
	tok, exp, err := store.LoadToken(w.Ctx, w.Pool, box, soon, now)
	if err != nil || tok != "new-token" || !exp.Equal(newExp) {
		t.Fatalf("soon: token %q exp %v err %v", tok, exp, err)
	}
	if tok, _, _ := store.LoadToken(w.Ctx, w.Pool, box, late, now); tok != "old-late" {
		t.Fatalf("late token changed to %q", tok)
	}
}

func TestRefresh_190(t *testing.T) {
	w := scenario.New(t)
	box := tokenBox(t)
	now := w.Clock.Now()
	bad, good := w.Account("bad"), w.Account("good")
	giveToken(t, w, box, bad, "bad-token", now.Add(24*time.Hour))
	giveToken(t, w, box, good, "good-token", now.Add(24*time.Hour))
	w.Meta.SetRefresh(meta.TokenGrant{Token: "fresh", ExpiresAt: now.Add(60 * 24 * time.Hour)})
	w.Meta.Script(metafake.KindRefreshToken, "", &meta.GraphError{HTTPStatus: 400, Code: 190, Message: "expired"})

	if err := dispatch.RefreshTokens(w.Ctx, w.Pool, w.Clock, w.Meta, box); err != nil {
		t.Fatal(err)
	}
	var status string
	var paused time.Time
	if err := w.Pool.QueryRow(w.Ctx, `SELECT a.status, b.paused_until FROM ig_accounts a
		JOIN rate_buckets b ON b.ig_account_id = a.id AND b.limit_kind = 'all' WHERE a.id = $1`, bad).Scan(&status, &paused); err != nil {
		t.Fatal(err)
	}
	if status != "token_expired" || paused.Before(now.Add(store.AccountPauseUntilReconnect-time.Minute)) {
		t.Fatalf("status %q paused_until %v", status, paused)
	}
	// The other account was still refreshed.
	if tok, _, _ := store.LoadToken(w.Ctx, w.Pool, box, good, now); tok != "fresh" {
		t.Fatalf("good account token = %q, want fresh", tok)
	}
}

func TestRefresh_OtherErrorLogsAndContinues(t *testing.T) {
	w := scenario.New(t)
	box := tokenBox(t)
	now := w.Clock.Now()
	a, b := w.Account("a"), w.Account("b")
	giveToken(t, w, box, a, "tok-a", now.Add(24*time.Hour))
	giveToken(t, w, box, b, "tok-b", now.Add(24*time.Hour))
	w.Meta.SetRefresh(meta.TokenGrant{Token: "fresh", ExpiresAt: now.Add(60 * 24 * time.Hour)})
	w.Meta.Script(metafake.KindRefreshToken, "", &meta.GraphError{HTTPStatus: 503})

	_ = dispatch.RefreshTokens(w.Ctx, w.Pool, w.Clock, w.Meta, box)
	var status string
	if err := w.Pool.QueryRow(w.Ctx, `SELECT status FROM ig_accounts WHERE id = $1`, a).Scan(&status); err != nil || status != "active" {
		t.Fatalf("status %q err %v: a 503 must not expire the account", status, err)
	}
	if tok, _, _ := store.LoadToken(w.Ctx, w.Pool, box, b, now); tok != "fresh" {
		t.Fatalf("b token = %q, want fresh", tok)
	}
}
