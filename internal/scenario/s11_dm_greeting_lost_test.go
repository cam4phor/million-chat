package scenario

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// dmGreetingSetup: ann's window is open (she DMed), then she comments; the
// greeting goes as a DM with text "Hi!".
func dmGreetingSetup(t *testing.T) (w *World, acct, wf int64) {
	t.Helper()
	w = New(t)
	acct = w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{Steps: []model.StepSpec{
		{Kind: "greeting", Config: json.RawMessage(`{"text":"Hi!","button_title":"Send"}`)},
		{Kind: "follow_gate"}, {Kind: "link"},
	}})
	w.DM(acct, "ann", "hello")
	w.Comment(acct, media, "ann", "link")
	if r := w.RunOf(wf, "ann"); r.LimitKind != model.LimitSendAPI {
		t.Fatalf("run = %+v, want greeting on send_api", r)
	}
	return w, acct, wf
}

// TestS11_DMGreetingLost: the DM greeting returns code 1 and did not arrive:
// the delivery check after 30 s finds nothing, the greeting is sent once
// more, and a code 1 on that re-send fails the run as uncertain.
func TestS11_DMGreetingLost(t *testing.T) {
	w, _, wf := dmGreetingSetup(t)
	codeOne := &meta.GraphError{HTTPStatus: 500, Code: 1}
	w.Meta.Script(metafake.KindSendDM, "ann", codeOne, codeOne)

	w.Tick()
	run := w.RunOf(wf, "ann")
	if run.Step != model.StepDeliveryCheck || run.State != model.StateQueued ||
		!run.DueAt.Equal(w.Clock.Now().Add(engine.DeliveryCheckWait)) {
		t.Fatalf("run = %+v, want delivery_check due in 30 s", run)
	}

	w.RunFor(2 * time.Minute)
	run = w.RunOf(wf, "ann")
	if run.State != model.StateFailed || !run.GreetingResent || run.Attempt != 2 {
		t.Fatalf("run = %+v, want Failed after one re-send", run)
	}
	want := []metafake.CallKind{metafake.KindSendDM, metafake.KindRecentOutgoing, metafake.KindSendDM}
	if got := w.callKinds(); !sameKinds(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	l := w.Ledger(run.ID)
	if last := l[len(l)-1]; last.Step != model.StepGreeting || last.Attempt != 2 || last.State != "uncertain" {
		t.Fatalf("ledger = %+v, want greeting uncertain at attempt 2", l)
	}
}
