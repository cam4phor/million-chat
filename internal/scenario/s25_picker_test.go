package scenario

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

func pickerPayload(wf int64, issued time.Time) string {
	return fmt.Sprintf("p:%d:%d", wf, issued.Unix())
}

// TestS25_Picker: three reels share the DM keyword LINK; a DM "LINK" gets a
// reel picker, and a card tap starts a dm-origin run for that reel.
func TestS25_Picker(t *testing.T) {
	setup := func(t *testing.T) (w *World, acct int64, wfs []int64) {
		w = New(t)
		acct = w.Account("acct")
		for range 3 {
			wf, _ := w.Reel(acct, ReelOpts{DMKeyword: "LINK"})
			wfs = append(wfs, wf)
			w.Clock.Advance(time.Hour) // A, B, C published an hour apart
		}
		w.Reel(acct, ReelOpts{DMKeyword: "GUIDE"}) // other keyword
		w.Reel(acct, ReelOpts{})                   // no DM keyword
		return w, acct, wfs
	}

	t.Run("DM gets one picker with three cards", func(t *testing.T) {
		w, acct, wfs := setup(t)
		w.DM(acct, "ann", "link")
		calls := w.Meta.Calls()
		if len(calls) != 1 || calls[0].Kind != metafake.KindSendDM || calls[0].IGUserID != "ann" || calls[0].Acct != acct {
			t.Fatalf("calls = %+v, want one SendDM to ann", calls)
		}
		var got []string
		for _, b := range calls[0].Buttons {
			got = append(got, b.Payload)
		}
		now := w.Clock.Now()
		want := []string{pickerPayload(wfs[2], now), pickerPayload(wfs[1], now), pickerPayload(wfs[0], now)}
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Fatalf("card payloads = %v, want newest first %v", got, want)
		}
		if w.RunCount() != 0 {
			t.Fatalf("runs = %d, want 0 before a card is tapped", w.RunCount())
		}
	})

	t.Run("card tap starts a dm run after the greeting", func(t *testing.T) {
		w, acct, wfs := setup(t)
		w.DM(acct, "ann", "LINK")
		issued := w.Clock.Now()
		w.Clock.Advance(10 * time.Minute)
		w.Tap(acct, "ann", pickerPayload(wfs[1], issued))
		run := w.RunOf(wfs[1], "ann")
		if run.Origin != "dm" || run.CommentID != nil || run.Step != model.StepFollowCheck ||
			run.State != model.StateQueued || run.Attempt != 1 || len(run.Steps) != 3 {
			t.Fatalf("run = %+v, want dm run Queued on follow_check", run)
		}
		if w.RunCount() != 1 {
			t.Fatalf("runs = %d, want 1", w.RunCount())
		}
		// Tapping the same card again is a picker tap on an existing run: no new run.
		w.Tap(acct, "ann", pickerPayload(wfs[1], issued))
		if w.RunCount() != 1 {
			t.Fatalf("runs = %d after second tap, want 1", w.RunCount())
		}
		sameRun(t, run, w.RunOf(wfs[1], "ann"))
	})

	t.Run("rejected cards", func(t *testing.T) {
		w, acct, wfs := setup(t)
		other := w.Account("other")
		now := w.Clock.Now()
		w.Tap(acct, "ann", pickerPayload(wfs[2], now.Add(-48*time.Hour))) // issued 48 h ago
		w.Tap(acct, "ann", pickerPayload(wfs[2], now.Add(-23*time.Hour))) // exactly 23 h: not less
		w.Tap(other, "ann", pickerPayload(wfs[2], now))                   // another account's entry
		w.exec(`UPDATE workflows SET status = 'paused' WHERE id = $1`, wfs[0])
		w.Tap(acct, "ann", pickerPayload(wfs[0], now)) // workflow no longer active
		w.Tap(acct, "ann", "p:nonsense")
		if n := w.RunCount(); n != 0 {
			t.Fatalf("runs = %d, want 0", n)
		}
	})

	t.Run("one active reel advances without a picker", func(t *testing.T) {
		w := New(t)
		acct := w.Account("acct")
		wf, _ := w.Reel(acct, ReelOpts{DMKeyword: "LINK"})
		paused, _ := w.Reel(acct, ReelOpts{DMKeyword: "LINK", Paused: true})
		w.DM(acct, "ann", "LINK!")
		if calls := w.Meta.Calls(); len(calls) != 0 {
			t.Fatalf("calls = %+v, want none", calls)
		}
		if run := w.RunOf(wf, "ann"); run.Origin != "dm" || run.Step != model.StepFollowCheck {
			t.Fatalf("run = %+v", run)
		}
		if w.RunCount() != 1 {
			t.Fatalf("runs = %d, want 1 (paused reel %d not used)", w.RunCount(), paused)
		}
	})

	t.Run("newest ten cards at most", func(t *testing.T) {
		w := New(t)
		acct := w.Account("acct")
		var wfs []int64
		for range 12 {
			wf, _ := w.Reel(acct, ReelOpts{DMKeyword: "LINK"})
			wfs = append(wfs, wf)
			w.Clock.Advance(time.Minute)
		}
		w.DM(acct, "ann", "LINK")
		calls := w.Meta.Calls()
		if len(calls) != 1 || len(calls[0].Buttons) != 10 {
			t.Fatalf("calls = %+v, want one SendDM with 10 cards", calls)
		}
		if first, last := calls[0].Buttons[0].Payload, calls[0].Buttons[9].Payload; first != pickerPayload(wfs[11], w.Clock.Now()) ||
			last != pickerPayload(wfs[2], w.Clock.Now()) {
			t.Fatalf("cards run %s .. %s, want reels %d .. %d", first, last, wfs[11], wfs[2])
		}
	})

	t.Run("no keyword opens the window only", func(t *testing.T) {
		w, acct, _ := setup(t)
		w.DM(acct, "ann", "linked in bio?")
		if len(w.Meta.Calls()) != 0 || w.RunCount() != 0 {
			t.Fatalf("calls = %+v runs = %d, want none", w.Meta.Calls(), w.RunCount())
		}
		var n int
		if err := w.Pool.QueryRow(w.Ctx, `SELECT count(*) FROM contacts WHERE ig_user_id = 'ann' AND window_until = $1`,
			w.Clock.Now().Add(23*time.Hour)).Scan(&n); err != nil || n != 1 {
			t.Fatalf("contact with window = %d (%v), want 1", n, err)
		}
	})
}
