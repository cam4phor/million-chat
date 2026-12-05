package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/store"
	"github.com/million-chat/mc/internal/store/storetest"
)

// TestCreateBuckets: six rows with the design §8.6 defaults, next_slot = now,
// and a second call changes nothing.
func TestCreateBuckets(t *testing.T) {
	ctx := context.Background()
	pool := storetest.MigratedDB(t)
	var acct int64
	if err := pool.QueryRow(ctx, `
		WITH u AS (INSERT INTO users (email) VALUES ('a@example.test') RETURNING id),
		     ws AS (INSERT INTO workspaces (owner_id) SELECT id FROM u RETURNING id)
		INSERT INTO ig_accounts (workspace_id, ig_user_id, status) SELECT id, 'x', 'active' FROM ws RETURNING id`).Scan(&acct); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 2; i++ {
		if err := store.InTx(ctx, pool, func(tx pgx.Tx) error { return store.CreateBuckets(ctx, tx, acct, now) }); err != nil {
			t.Fatalf("CreateBuckets call %d: %v", i+1, err)
		}
	}
	want := map[model.LimitKind][2]float64{
		model.LimitPrivateReply: {float64(engine.PrivateReplyStartPerHour), float64(engine.PrivateReplyCeilingHour)},
		model.LimitSendAPI:      {float64(engine.SendAPIPerSecond * 3600), float64(engine.SendAPIPerSecond * 3600)},
		model.LimitCommentReply: {float64(engine.CommentReplyPerHour), float64(engine.CommentReplyPerHour)},
		model.LimitProfileRead:  {float64(engine.ProfileReadPerHour), float64(engine.ProfileReadPerHour)},
		model.LimitConvRead:     {float64(engine.ConvReadPerSecond * 3600), float64(engine.ConvReadPerSecond * 3600)},
		model.LimitAll:          {0, 0},
	}
	rows, err := pool.Query(ctx, `SELECT limit_kind, rate, ceiling, next_slot FROM rate_buckets WHERE ig_account_id = $1`, acct)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var kind model.LimitKind
		var rate, ceiling float64
		var slot time.Time
		if err := rows.Scan(&kind, &rate, &ceiling, &slot); err != nil {
			t.Fatal(err)
		}
		n++
		if w := want[kind]; rate != w[0] || ceiling != w[1] || !slot.Equal(now) {
			t.Errorf("%s: rate %v ceiling %v next_slot %v, want %v / %v / %v", kind, rate, ceiling, slot, w[0], w[1], now)
		}
	}
	if n != 6 {
		t.Fatalf("rows = %d, want 6", n)
	}
}

// The store defaults copy engine/limits.go.
func TestRatesMatchEngine(t *testing.T) {
	want := store.BucketRates{
		PrivateReplyStart: float64(engine.PrivateReplyStartPerHour), PrivateReplyCeiling: float64(engine.PrivateReplyCeilingHour),
		SendAPI: float64(engine.SendAPIPerSecond * 3600), CommentReply: float64(engine.CommentReplyPerHour),
		ProfileRead: float64(engine.ProfileReadPerHour), ConvRead: float64(engine.ConvReadPerSecond * 3600),
	}
	if store.Rates != want {
		t.Fatalf("store.Rates = %+v, want %+v", store.Rates, want)
	}
}

// Review item 6: the limits file must reach the buckets. CreateBuckets uses
// store.Rates, and SyncBucketRates moves the fixed-rate buckets of accounts
// already connected to it, leaving the greeting bucket (dashboard-owned) alone.
func TestBucketRatesFollowLimits(t *testing.T) {
	ctx := context.Background()
	pool := storetest.MigratedDB(t)
	old := store.Rates
	t.Cleanup(func() { store.Rates = old })

	newAcct := func(name string) int64 {
		var id int64
		if err := pool.QueryRow(ctx, `
			WITH u AS (INSERT INTO users (email) VALUES ($1 || '@example.test') RETURNING id),
			     ws AS (INSERT INTO workspaces (owner_id) SELECT id FROM u RETURNING id)
			INSERT INTO ig_accounts (workspace_id, ig_user_id, status) SELECT id, $1, 'active' FROM ws RETURNING id`, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	create := func(acct int64) {
		if err := store.InTx(ctx, pool, func(tx pgx.Tx) error { return store.CreateBuckets(ctx, tx, acct, now) }); err != nil {
			t.Fatal(err)
		}
	}
	rate := func(acct int64, kind string) (r, c float64) {
		if err := pool.QueryRow(ctx, `SELECT rate, ceiling FROM rate_buckets WHERE ig_account_id = $1 AND limit_kind = $2`, acct, kind).Scan(&r, &c); err != nil {
			t.Fatal(err)
		}
		return
	}

	existing := newAcct("old")
	create(existing)
	if _, err := pool.Exec(ctx, `UPDATE rate_buckets SET rate = 300, ceiling = 400 WHERE ig_account_id = $1 AND limit_kind = 'private_reply'`, existing); err != nil {
		t.Fatal(err)
	}

	store.Rates = store.BucketRates{PrivateReplyStart: 110, PrivateReplyCeiling: 700, SendAPI: 3600, CommentReply: 120, ProfileRead: 300, ConvRead: 7200}
	fresh := newAcct("new")
	create(fresh)
	for kind, want := range map[string][2]float64{"private_reply": {110, 700}, "send_api": {3600, 3600}, "comment_reply": {120, 120}, "profile_read": {300, 300}} {
		if r, c := rate(fresh, kind); r != want[0] || c != want[1] {
			t.Errorf("new account %s: rate %v ceiling %v, want %v / %v", kind, r, c, want[0], want[1])
		}
	}

	if err := store.SyncBucketRates(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for kind, want := range map[string][2]float64{"private_reply": {300, 400}, "send_api": {3600, 3600}, "comment_reply": {120, 120}, "profile_read": {300, 300}, "conv_read": {7200, 7200}} {
		if r, c := rate(existing, kind); r != want[0] || c != want[1] {
			t.Errorf("synced account %s: rate %v ceiling %v, want %v / %v", kind, r, c, want[0], want[1])
		}
	}
}
