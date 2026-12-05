package scenario

import (
	"fmt"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/ingest"
	"github.com/million-chat/mc/internal/model"
)

// TestS36_DMRouteReplay: the route job of one DM (one mid) runs a second time
// after the first committed and the run moved on (a River retry after a lost
// completion). The replay changes nothing: the run advanced once, and
// message_dedup.routed_at records the first routing.
func TestS36_DMRouteReplay(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{DMKeyword: "LINK"})
	w.Meta.SetFollows("ann", false)
	w.Comment(acct, media, "ann", "link")
	w.Tick()
	if r := w.RunOf(wf, "ann"); r.State != model.StateWaiting || r.Step != model.StepGreeting {
		t.Fatalf("run = %+v, want Waiting on greeting", r)
	}

	dmAt := w.Clock.Now()
	w.DM(acct, "ann", "LINK") // row 3: the answer to the greeting
	mid := fmt.Sprintf("mid_%d", w.mids)
	routedAt := w.RoutedAt(mid)
	if routedAt == nil || !routedAt.Equal(dmAt) {
		t.Fatalf("routed_at = %v, want %v", routedAt, dmAt)
	}

	w.RunFor(10 * time.Second) // follow check says no → follow ask sent
	before := w.RunOf(wf, "ann")
	if before.State != model.StateWaiting || before.Step != model.StepFollowAsk {
		t.Fatalf("run = %+v, want Waiting on follow_ask", before)
	}

	// The same route job again: same mid, same entry.
	entry := mustJSON(map[string]any{
		"sender": map[string]any{"id": "ann"}, "recipient": map[string]any{"id": w.igUserID(acct)},
		"timestamp": dmAt.UnixMilli(),
		"message":   map[string]any{"mid": mid, "text": "LINK"},
	})
	if _, err := w.River.Insert(w.Ctx, ingest.RouteArgs{Source: "message", AccountID: w.igUserID(acct),
		Entry: []byte(entry)}, nil); err != nil {
		t.Fatal(err)
	}
	w.Clock.Advance(time.Minute)
	w.workRouteJobs()

	after := w.RunOf(wf, "ann")
	if after.State != before.State || after.Step != before.Step || after.Attempt != before.Attempt {
		t.Fatalf("replay moved the run: before %+v after %+v", before, after)
	}
	if got := w.RoutedAt(mid); got == nil || !got.Equal(dmAt) {
		t.Fatalf("routed_at = %v, want %v (unchanged)", got, dmAt)
	}
}
