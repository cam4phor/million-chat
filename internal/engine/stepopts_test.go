package engine_test

import (
	"context"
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

func TestFollowGate_AsksUpToMaxAsks(t *testing.T) {
	f := newFixture(t, "active", &openWindow, `[{"kind":"greeting"},{"kind":"follow_gate","config":{"max_asks":2}},{"kind":"link"}]`)
	f.callable(t, model.StepFollowAsk, model.LimitSendAPI)
	tap := engine.Event{Kind: "tap", Step: model.StepFollowAsk}

	f.sendOnce(t, model.StepFollowAsk, model.LimitSendAPI, model.Outcome{Kind: "Next"})
	if f.run.State != model.StateWaiting {
		t.Fatalf("after ask 1: %s", f.run.State)
	}
	f.advance(t, tap)
	if r := f.load(t); r.Step != model.StepFollowCheck {
		t.Fatalf("after tap 1: step %s, want a new follow check", r.Step)
	}
	// The check says no: ask again.
	f.run = f.load(t)
	no := false
	f.sendOnce(t, model.StepFollowCheck, model.LimitProfileRead, model.Outcome{Kind: "Next", Followed: &no})
	if f.run.Step != model.StepFollowAsk {
		t.Fatalf("after check 2: step %s, want follow_ask", f.run.Step)
	}
	f.sendOnce(t, model.StepFollowAsk, model.LimitSendAPI, model.Outcome{Kind: "Next"})
	f.advance(t, tap)
	if r := f.load(t); r.Step != model.StepLink {
		t.Fatalf("after ask 2 tapped: step %s, want link", r.Step)
	}
}

func TestFollowGate_DefaultAsksOnce(t *testing.T) {
	f := newFixture(t, "active", &openWindow, defaultSteps)
	f.callable(t, model.StepFollowAsk, model.LimitSendAPI)
	f.sendOnce(t, model.StepFollowAsk, model.LimitSendAPI, model.Outcome{Kind: "Next"})
	f.advance(t, engine.Event{Kind: "tap", Step: model.StepFollowAsk})
	if r := f.load(t); r.Step != model.StepLink {
		t.Fatalf("step %s, want link", r.Step)
	}
}

func TestFollowGate_NoCheckSlotAfterLastAskSendsLink(t *testing.T) {
	f := newFixture(t, "active", &openWindow, defaultSteps)
	f.callable(t, model.StepFollowAsk, model.LimitSendAPI)
	f.sendOnce(t, model.StepFollowAsk, model.LimitSendAPI, model.Outcome{Kind: "Next"})
	// One ask already sent: a follow check that runs out of time now moves on.
	f.runAt(t, model.StateQueued, model.StepFollowCheck, model.LimitProfileRead, "")
	r := f.load(t)
	if err := store.InTx(context.Background(), f.pool, func(tx pgx.Tx) error {
		return engine.ApplyDeadlineRule(context.Background(), tx, f.clk, &r)
	}); err != nil {
		t.Fatal(err)
	}
	if r := f.load(t); r.Step != model.StepLink {
		t.Fatalf("step %s, want link", r.Step)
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
