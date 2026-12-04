package scenario_test

import (
	"context"
	"testing"

	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/scenario"
)

func TestWorld_Boots(t *testing.T) {
	w := scenario.New(t)
	acct := w.Account("creator")
	wf, media := w.Reel(acct, scenario.ReelOpts{Keywords: []string{"LINK"}})
	if acct == 0 || wf == 0 || media == "" {
		t.Fatalf("Account/Reel returned zero values: acct=%d wf=%d media=%q", acct, wf, media)
	}
	if got := w.Clock.Now().UTC().Format("2006-01-02T15:04Z"); got != "2026-12-07T10:00Z" {
		t.Fatalf("clock starts at %s, want 2026-12-07T10:00Z", got)
	}

	var steps []model.StepSpec
	var nBuckets int
	ctx := context.Background()
	if err := w.Pool.QueryRow(ctx, `SELECT live_steps FROM workflows WHERE id = $1`, wf).Scan(&steps); err != nil {
		t.Fatal(err)
	}
	if len(steps) != 3 || steps[0].Kind != "greeting" || steps[1].Kind != "follow_gate" || steps[2].Kind != "link" {
		t.Fatalf("default steps = %+v, want greeting, follow_gate, link", steps)
	}
	if err := w.Pool.QueryRow(ctx, `SELECT count(*) FROM rate_buckets WHERE ig_account_id = $1`, acct).Scan(&nBuckets); err != nil {
		t.Fatal(err)
	}
	if nBuckets != 6 {
		t.Fatalf("buckets = %d, want 6 (one per limit_kind)", nBuckets)
	}

	w.Tick()
	if calls := w.Meta.Calls(); len(calls) != 0 {
		t.Fatalf("Meta calls after an idle Tick = %+v, want none", calls)
	}
	if w.Payload(42, model.StepGreeting) != "r:42:greeting" {
		t.Fatalf("Payload = %q", w.Payload(42, model.StepGreeting))
	}
}

// Two Worlds in one process get separate databases.
func TestWorld_Isolated(t *testing.T) {
	a, b := scenario.New(t), scenario.New(t)
	a.Account("creator")
	var n int
	if err := b.Pool.QueryRow(context.Background(), `SELECT count(*) FROM ig_accounts`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("second World sees %d accounts, want 0", n)
	}
}
