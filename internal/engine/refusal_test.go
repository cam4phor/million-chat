package engine_test

import (
	"context"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/model"
)

// Review item 3: Meta refusing first DMs with 100/2534001. The live account
// saw every first DM refused for 26 minutes on 3 Dec. One or two refusals
// fail their runs as before; the third in a row pauses first DMs for 15 min
// (doubling to 60) and keeps the run queued. A sent first DM ends the streak.
func TestGreetingRefusalStreakPausesFirstDMs(t *testing.T) {
	f := newFixture(t, "active", nil, defaultSteps)
	f.callable(t, model.StepGreeting, model.LimitPrivateReply)
	refused := model.Outcome{Kind: "Fail", Code: 100, Subcode: 2534001}
	paused := func() time.Duration {
		until, _ := f.pausedUntil(t, model.LimitPrivateReply)
		if until == nil || !until.After(f.clk.Now()) {
			return 0
		}
		return until.Sub(f.clk.Now()).Round(time.Second)
	}

	for i, want := range []model.State{model.StateFailed, model.StateFailed} {
		f.sendOnce(t, model.StepGreeting, model.LimitPrivateReply, refused)
		if f.run.State != want || paused() != 0 {
			t.Fatalf("refusal %d: state %s, paused %v; want %s and no pause", i+1, f.run.State, paused(), want)
		}
	}
	for i, want := range []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour, time.Hour} {
		f.sendOnce(t, model.StepGreeting, model.LimitPrivateReply, refused)
		if f.run.State != model.StateQueued || f.run.Step != model.StepGreeting || paused() != want {
			t.Fatalf("refusal %d: state %s step %s, paused %v; want Queued greeting, paused %v", i+3, f.run.State, f.run.Step, paused(), want)
		}
		f.clk.Advance(want)
	}

	f.sendOnce(t, model.StepGreeting, model.LimitPrivateReply, model.Outcome{Kind: "Next"})
	var streak int
	if err := f.pool.QueryRow(context.Background(), `SELECT refusal_streak FROM rate_buckets WHERE ig_account_id = $1 AND limit_kind = 'private_reply'`,
		f.run.IGAccountID).Scan(&streak); err != nil {
		t.Fatal(err)
	}
	if streak != 0 {
		t.Fatalf("streak after a sent greeting = %d, want 0", streak)
	}
}
