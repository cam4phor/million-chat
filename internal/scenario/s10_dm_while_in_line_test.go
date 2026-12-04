package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// TestS10_DMWhileInLine: a DM "LINK" from someone whose greeting waits at
// place 500 moves the greeting to the Send API row, place kept.
func TestS10_DMWhileInLine(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	wf, media := w.Reel(acct, ReelOpts{DMKeyword: "LINK"})
	// 499 greetings ahead in the private_reply line.
	w.exec(`INSERT INTO contacts (ig_account_id, ig_user_id) SELECT $1, 'p' || g FROM generate_series(1, 499) g`, acct)
	w.exec(`INSERT INTO runs (workflow_id, steps, ig_account_id, contact_id, origin, state, step, limit_kind, created_at, due_at)
		SELECT $1, live_steps, $2, c.id, 'comment', 'Queued', 'greeting', 'private_reply', $3, $3
		FROM workflows, contacts c WHERE workflows.id = $1 AND c.ig_user_id LIKE 'p%'`, wf, acct, w.Clock.Now().Add(-time.Hour))
	w.Comment(acct, media, "ann", "link")
	before := w.RunOf(wf, "ann")
	if before.LimitKind != model.LimitPrivateReply || before.State != model.StateQueued {
		t.Fatalf("before DM: %+v", before)
	}

	w.Clock.Advance(time.Minute)
	dmAt := w.Clock.Now()
	w.DM(acct, "ann", "LINK")
	after := w.RunOf(wf, "ann")
	if after.LimitKind != model.LimitSendAPI || after.State != model.StateQueued || after.Step != model.StepGreeting ||
		after.Attempt != 1 || !after.CreatedAt.Equal(before.CreatedAt) {
		t.Fatalf("after DM: %+v, want Queued greeting on send_api, place kept", after)
	}
	var window time.Time
	if err := w.Pool.QueryRow(w.Ctx, `SELECT window_until FROM contacts WHERE id = $1`, after.ContactID).Scan(&window); err != nil {
		t.Fatal(err)
	}
	if want := dmAt.Add(engine.WindowMargin); !window.Equal(want) {
		t.Fatalf("window_until = %v, want %v", window, want)
	}
	if w.RunCount() != 500 {
		t.Fatalf("runs = %d, want 500", w.RunCount())
	}
	t.Run("DM greeting without buttons, then follow_check", func(t *testing.T) {
		w.Tick()
		calls := w.Meta.Calls()
		if len(calls) != 1 || calls[0].Kind != metafake.KindSendDM || calls[0].IGUserID != "ann" || len(calls[0].Buttons) != 0 {
			t.Fatalf("calls = %+v, want one DM greeting to ann without buttons", calls)
		}
		if got := w.RunOf(wf, "ann"); got.Step != model.StepFollowCheck || got.State != model.StateQueued {
			t.Fatalf("run = %+v, want Queued on follow_check", got)
		}
	})
}
