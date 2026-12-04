package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/model"
)

// TestS22_Unpublish: runs Expire (by unpublish); a later DM "LINK" changes
// nothing; a new comment is stored with outcome no_workflow.
func TestS22_Unpublish(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{DMKeyword: "LINK"})
	w.Comment(acct, media, "ann", "link")
	w.Comment(acct, media, "bob", "link")
	w.sentWaiting(w.RunOf(wf, "bob").ID, model.StepGreeting)

	if err := engine.Unpublish(w.Ctx, w.Pool, w.Clock, wf); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{"ann", "bob"} {
		if r := w.RunOf(wf, u); r.State != model.StateExpired || r.ExpiredBy != "unpublish" {
			t.Fatalf("%s = %+v, want Expired by unpublish", u, r)
		}
	}

	w.DM(acct, "ann", "LINK")
	if r := w.RunOf(wf, "ann"); r.State != model.StateExpired || r.ExpiredBy != "unpublish" {
		t.Fatalf("after DM: %+v, want unchanged", r)
	}
	if n := w.RunCount(); n != 2 {
		t.Fatalf("runs = %d, want 2", n)
	}

	id := w.Comment(acct, media, "cara", "link")
	if got := w.Outcome(id); got != "no_workflow" {
		t.Fatalf("outcome = %q, want no_workflow", got)
	}
	if n := w.RunCount(); n != 2 {
		t.Fatalf("runs = %d, want 2", n)
	}
	w.RunFor(time.Minute)
	if got := w.Meta.Calls(); len(got) != 0 {
		t.Fatalf("calls = %+v, want none", got)
	}

	if err := engine.Unpublish(w.Ctx, w.Pool, w.Clock, wf); err != nil { // repeat: no-op
		t.Fatal(err)
	}
}

// TestS22_UnpublishDuringCall (R36f): the workflow is unpublished while a
// greeting is in Calling; the call is recorded and the run is Expired by
// unpublish instead of advancing.
func TestS22_UnpublishDuringCall(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T) (*World, int64){
		"dm greeting moves on": func(t *testing.T) (*World, int64) { w, _, wf := dmGreetingSetup(t); return w, wf },
		"button greeting waits": func(t *testing.T) (*World, int64) {
			w := New(t)
			acct := w.Account("acct")
			wf, media := w.Reel(acct, ReelOpts{})
			w.Comment(acct, media, "ann", "link")
			return w, wf
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, wf := setup(t)
			run := w.RunOf(wf, "ann")
			finish := w.StartStep(run.ID)
			if err := engine.Unpublish(w.Ctx, w.Pool, w.Clock, wf); err != nil {
				t.Fatal(err)
			}
			if r := w.RunOf(wf, "ann"); r.State != model.StateCalling {
				t.Fatalf("Unpublish touched a Calling run: %+v", r)
			}
			finish()

			got := w.RunOf(wf, "ann")
			if got.State != model.StateExpired || got.ExpiredBy != "unpublish" {
				t.Fatalf("run = %+v, want Expired by unpublish", got)
			}
			l := w.Ledger(run.ID)
			if len(l) != 1 || l[0].Step != model.StepGreeting || l[0].State != "sent" {
				t.Fatalf("ledger = %+v, want greeting sent", l)
			}
			if err := engine.Unpublish(w.Ctx, w.Pool, w.Clock, wf); err != nil {
				t.Fatal(err)
			}
		})
	}
}
