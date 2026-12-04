package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

func (w *World) dmCount(user, text string) int {
	n := 0
	for _, c := range w.Meta.Calls() {
		if c.Kind == metafake.KindSendDM && c.IGUserID == user && c.Text == text {
			n++
		}
	}
	return n
}

// TestSweeper_DMGreetingDiedDelivered (R33): the worker dies in a DM greeting
// that was delivered at call start. The sweeper resolves it as Check; the
// delivery check looks from the call's start, finds the greeting and sends no
// second one.
func TestSweeper_DMGreetingDiedDelivered(t *testing.T) {
	w, _, wf := dmGreetingSetup(t)
	run := w.RunOf(wf, "ann")
	_ = w.StartStep(run.ID) // never finishes
	w.Meta.MarkDeliveredAt("ann", "Hi!", w.Clock.Now())

	w.RunFor(5 * time.Minute)
	got := w.RunOf(wf, "ann")
	if got.State != model.StateDone || got.GreetingResent {
		t.Fatalf("run = %+v, want Done without a re-send", got)
	}
	if n := w.dmCount("ann", "Hi!"); n != 0 {
		// The dead worker never reached Meta in this test; the greeting is "delivered" by the mark.
		t.Fatalf("greeting DMs = %d, want 0 (the call never ran)", n)
	}
}

// TestSweeper_LateGreetingFinishIgnored (R34): after the sweeper moved the run
// to the delivery check and it is Calling, the hung worker's late greeting
// result changes nothing.
func TestSweeper_LateGreetingFinishIgnored(t *testing.T) {
	w, _, wf := dmGreetingSetup(t)
	run := w.RunOf(wf, "ann")
	lateGreeting := w.StartStep(run.ID)

	w.Clock.Advance(3 * time.Minute)
	w.sweep()
	if got := w.RunOf(wf, "ann"); got.Step != model.StepDeliveryCheck || got.State != model.StateQueued {
		t.Fatalf("after sweep: %+v, want Queued delivery_check", got)
	}
	w.Clock.Advance(time.Minute)
	_ = w.StartStep(run.ID) // the delivery check is Calling
	before := w.RunOf(wf, "ann")
	ledger := w.Ledger(run.ID)

	lateGreeting()
	after := w.RunOf(wf, "ann")
	if after.State != model.StateCalling || after.Step != model.StepDeliveryCheck || after.Attempt != before.Attempt {
		t.Fatalf("run = %+v, want unchanged %+v", after, before)
	}
	if got := w.Ledger(run.ID); len(got) != len(ledger) || got[0] != ledger[0] {
		t.Fatalf("ledger = %+v, want %+v", got, ledger)
	}
}
