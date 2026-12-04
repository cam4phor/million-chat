package scenario

import (
	"errors"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// A token that cannot be loaded sent nothing: the link step must not be marked
// delivery-uncertain (design §4.2 Delivery, §8.7).
func TestTokenLoadFailure_LinkNotUncertain(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		wantState model.State
	}{
		{"unreadable token fails the run", &meta.NotSentError{Err: errors.New("unreadable")}, model.StateFailed},
		{"db error retries", &meta.NotSentError{Err: errors.New("db"), Retryable: true}, model.StateQueued},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := New(t)
			acct := w.Account("acct")
			wf, media := w.Reel(acct, ReelOpts{})
			w.Meta.Script(metafake.KindSendDM, "ann", c.err)
			w.Comment(acct, media, "ann", "link")
			w.RunFor(time.Minute)
			run := w.RunOf(wf, "ann")
			w.Tap(acct, "ann", w.Payload(run.ID, model.StepGreeting))
			w.RunFor(time.Minute)

			run = w.RunOf(wf, "ann")
			for _, l := range w.Ledger(run.ID) {
				if l.State == "uncertain" {
					t.Fatalf("ledger = %+v, want no uncertain row", w.Ledger(run.ID))
				}
			}
			if c.wantState == model.StateFailed && run.State != model.StateFailed {
				t.Fatalf("run = %s, want Failed", run.State)
			}
			if c.wantState == model.StateQueued && run.State == model.StateFailed {
				t.Fatalf("run = %s, want not Failed", run.State)
			}
		})
	}
}
