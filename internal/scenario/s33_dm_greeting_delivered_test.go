package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// TestS33_DMGreetingDelivered: the DM greeting returns code 1 but did arrive:
// the delivery check finds it, the greeting is recorded sent and the run moves
// on with no second greeting.
func TestS33_DMGreetingDelivered(t *testing.T) {
	w, _, wf := dmGreetingSetup(t)
	w.Meta.Script(metafake.KindSendDM, "ann", &meta.GraphError{HTTPStatus: 500, Code: 1})
	w.Meta.MarkDelivered("ann", "Hi!")

	w.RunFor(2 * time.Minute)
	run := w.RunOf(wf, "ann")
	if run.State != model.StateDone || run.GreetingResent {
		t.Fatalf("run = %+v, want Done without a re-send", run)
	}
	greetings := 0
	for _, c := range w.Meta.Calls() {
		if c.Kind == metafake.KindSendDM && c.Text == "Hi!" {
			greetings++
		}
	}
	if greetings != 1 {
		t.Fatalf("greeting DMs = %d, want 1; calls %v", greetings, w.callKinds())
	}
	var greeting []model.RunStep
	for _, s := range w.Ledger(run.ID) {
		if s.Step == model.StepGreeting {
			greeting = append(greeting, s)
		}
	}
	if len(greeting) != 1 || greeting[0].State != "sent" || greeting[0].Attempt != 1 {
		t.Fatalf("greeting ledger = %+v, want sent at attempt 1", greeting)
	}
}
