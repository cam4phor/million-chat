package scenario

import (
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// TestS34_RepeatResend: a greeting sent 2 h ago and not tapped is sent once
// more to the new comment; a third comment is a repeat.
func TestS34_RepeatResend(t *testing.T) {
	w, acct, wf, media, first := repeatSetup(t)
	w.RunFor(time.Minute) // the first greeting goes out
	run := w.RunOf(wf, "ann")
	if run.State != model.StateWaiting || run.Step != model.StepGreeting {
		t.Fatalf("run = %+v, want Waiting on greeting", run)
	}
	w.Clock.Advance(2 * time.Hour)

	second := w.Comment(acct, media, "ann", "LINK")
	if got := w.Outcome(second); got != "repeat_resent" {
		t.Fatalf("outcome = %q, want repeat_resent", got)
	}
	after := w.RunOf(wf, "ann")
	if *after.CommentID != second || !after.GreetingResent || after.Attempt != 2 ||
		after.Step != "greeting" || after.State != "Queued" {
		t.Fatalf("run = %+v (first comment %s)", after, first)
	}

	w.RunFor(time.Minute) // the resent greeting goes out
	third := w.Comment(acct, media, "ann", "LINK")
	if got := w.Outcome(third); got != "repeat" {
		t.Fatalf("third outcome = %q, want repeat", got)
	}
	if again := w.RunOf(wf, "ann"); *again.CommentID != second || again.Attempt != 2 || again.State != model.StateWaiting {
		t.Fatalf("run changed: %+v", again)
	}

	t.Run("second private reply", func(t *testing.T) {
		calls := w.Meta.Calls()
		if len(calls) != 2 || calls[0].CommentID != first || calls[1].CommentID != second ||
			calls[1].Kind != metafake.KindPrivateReply {
			t.Fatalf("calls = %+v, want private replies to %s then %s", calls, first, second)
		}
	})
	t.Run("tap on the first button", func(t *testing.T) {
		w.Tap(acct, "ann", w.Meta.Calls()[0].Buttons[0].Payload)
		if got := w.RunOf(wf, "ann"); got.Step != model.StepFollowCheck || got.State != model.StateQueued {
			t.Fatalf("run = %+v, want Queued on follow_check", got)
		}
	})
}
