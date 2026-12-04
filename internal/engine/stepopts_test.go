package engine_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/store"
)

// sendOnce takes the run (at its current attempt) through one call of step
// that ends with o.
func (f *fixture) sendOnce(t *testing.T, step model.Step, kind model.LimitKind, o model.Outcome) {
	t.Helper()
	f.runAt(t, model.StateDispatched, step, kind, "")
	c := f.begin(t)
	if c == nil {
		t.Fatal("Begin returned nil")
	}
	f.clk.Advance(time.Second)
	f.finish(t, c, o)
	f.run = f.load(t)
}

const gateSteps = `[{"kind":"greeting"},{"kind":"follow_gate","config":%s},{"kind":"link"}]`

// askAndTap sends one follow ask and taps its Done button.
func (f *fixture) askAndTap(t *testing.T) {
	t.Helper()
	f.sendOnce(t, model.StepFollowAsk, model.LimitSendAPI, model.Outcome{Kind: "Next"})
	if f.run.State != model.StateWaiting {
		t.Fatalf("after ask: %s", f.run.State)
	}
	f.advance(t, engine.Event{Kind: "tap", Step: model.StepFollowAsk})
	f.run = f.load(t)
}

// check runs one follow check with the given answer.
func (f *fixture) check(t *testing.T, follows bool) {
	t.Helper()
	f.sendOnce(t, model.StepFollowCheck, model.LimitProfileRead, model.Outcome{Kind: "Next", Followed: &follows})
}

func gateFixture(t *testing.T, cfg string) *fixture {
	f := newFixture(t, "active", &openWindow, fmt.Sprintf(gateSteps, cfg))
	f.callable(t, model.StepFollowAsk, model.LimitSendAPI)
	return f
}

func TestFollowGate_StopsWhenStillNotFollowing(t *testing.T) {
	f := gateFixture(t, `{"max_asks":2}`)
	f.askAndTap(t)
	if f.run.Step != model.StepFollowCheck {
		t.Fatalf("after tap 1: step %s, want a new check", f.run.Step)
	}
	f.check(t, false)
	if f.run.Step != model.StepFollowAsk {
		t.Fatalf("after check 1: step %s, want ask 2", f.run.Step)
	}
	f.askAndTap(t)
	if f.run.Step != model.StepFollowCheck {
		t.Fatalf("after tap 2: step %s, want a last check", f.run.Step)
	}
	f.check(t, false)
	if f.run.State != model.StateExpired || f.run.ExpiredBy != "not_following" {
		t.Fatalf("run = %s by %q, want Expired by not_following", f.run.State, f.run.ExpiredBy)
	}
	if st, _ := f.ledgerRow(t, model.StepLink, f.run.Attempt); st != "" {
		t.Fatalf("link ledger = %q, want no link", st)
	}
}

func TestFollowGate_FollowAfterAskSendsLink(t *testing.T) {
	f := gateFixture(t, `{}`) // defaults: one ask, stop
	f.askAndTap(t)
	f.check(t, true)
	if f.run.Step != model.StepLink || f.run.State != model.StateQueued {
		t.Fatalf("run = %s %s, want link queued", f.run.State, f.run.Step)
	}
}

func TestFollowGate_DefaultAsksOnceThenStops(t *testing.T) {
	f := gateFixture(t, `{}`)
	f.askAndTap(t)
	f.check(t, false)
	if f.run.State != model.StateExpired || f.run.ExpiredBy != "not_following" {
		t.Fatalf("run = %s by %q", f.run.State, f.run.ExpiredBy)
	}
}

func TestFollowGate_ContinueSendsLinkAfterLastAsk(t *testing.T) {
	f := gateFixture(t, `{"max_asks":2,"if_not_following":"continue"}`)
	f.askAndTap(t)
	f.check(t, false)
	f.askAndTap(t)
	if f.run.Step != model.StepLink {
		t.Fatalf("after tap 2: step %s, want link", f.run.Step)
	}
}

func TestFollowGate_NoCheckSlotAfterLastAsk(t *testing.T) {
	for _, c := range []struct {
		cfg       string
		wantState model.State
		wantStep  model.Step
	}{
		{`{}`, model.StateExpired, model.StepFollowCheck},
		{`{"if_not_following":"continue"}`, model.StateQueued, model.StepLink},
	} {
		f := gateFixture(t, c.cfg)
		f.sendOnce(t, model.StepFollowAsk, model.LimitSendAPI, model.Outcome{Kind: "Next"})
		f.runAt(t, model.StateQueued, model.StepFollowCheck, model.LimitProfileRead, "")
		r := f.load(t)
		if err := store.InTx(context.Background(), f.pool, func(tx pgx.Tx) error {
			return engine.ApplyDeadlineRule(context.Background(), tx, f.clk, &r)
		}); err != nil {
			t.Fatal(err)
		}
		if r := f.load(t); r.State != c.wantState || r.Step != c.wantStep {
			t.Fatalf("%s: run = %s %s, want %s %s", c.cfg, r.State, r.Step, c.wantState, c.wantStep)
		}
	}
}

func TestStepRetries_UncertainSendRetriedThenFails(t *testing.T) {
	f := newFixture(t, "active", &openWindow, `[{"kind":"greeting"},{"kind":"link","config":{"text":"x","url":"https://a.test","retries":2}}]`)
	f.callable(t, model.StepLink, model.LimitSendAPI)
	for i := 1; i <= 2; i++ {
		f.sendOnce(t, model.StepLink, model.LimitSendAPI, model.Outcome{Kind: "Uncertain", Code: 2})
		if f.run.State != model.StateQueued || f.run.Step != model.StepLink || f.run.Attempt != i+1 {
			t.Fatalf("after uncertain %d: %s %s attempt %d", i, f.run.State, f.run.Step, f.run.Attempt)
		}
	}
	f.sendOnce(t, model.StepLink, model.LimitSendAPI, model.Outcome{Kind: "Uncertain", Code: 2})
	if f.run.State != model.StateFailed {
		t.Fatalf("after 3rd uncertain: %s, want Failed", f.run.State)
	}
	if st, _ := f.ledgerRow(t, model.StepLink, 3); st != "uncertain" {
		t.Fatalf("ledger = %q", st)
	}
}

func TestStepRetries_DefaultNoRetry(t *testing.T) {
	f := newFixture(t, "active", &openWindow, defaultSteps)
	f.callable(t, model.StepLink, model.LimitSendAPI)
	f.sendOnce(t, model.StepLink, model.LimitSendAPI, model.Outcome{Kind: "Uncertain", Code: 2})
	if f.run.State != model.StateFailed {
		t.Fatalf("state %s, want Failed", f.run.State)
	}
}

func TestOptionsFor_Clamps(t *testing.T) {
	var specs []model.StepSpec
	specs = append(specs, model.StepSpec{Kind: "greeting", Config: []byte(`{"retries":99}`)},
		model.StepSpec{Kind: "follow_gate", Config: []byte(`{"max_asks":-3}`)})
	if o := engine.OptionsFor(specs, model.StepDeliveryCheck); o.Retries != engine.MaxStepRetries {
		t.Fatalf("greeting retries = %d", o.Retries)
	}
	if o := engine.OptionsFor(specs, model.StepFollowCheck); o.MaxAsks != 1 {
		t.Fatalf("max asks = %d", o.MaxAsks)
	}
}

// openWindow keeps the contact's messaging window open through each test.
var openWindow = t0.Add(24 * time.Hour)
