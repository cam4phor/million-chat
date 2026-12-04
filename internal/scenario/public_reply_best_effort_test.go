package scenario

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/model"
)

// R44: the public reply is best-effort (design §8.6). An error on it that is
// not a throttle and not 190/368 is written to the ledger and the run goes on
// to the greeting.
func TestPublicReply_ErrorStillSendsGreeting(t *testing.T) {
	steps := []model.StepSpec{
		{Kind: "public_reply", Config: json.RawMessage(`{"text":"check your DMs"}`)},
		{Kind: "greeting", Config: json.RawMessage(`{"text":"hi"}`)},
		{Kind: "link", Config: json.RawMessage(`{}`)},
	}
	cases := []struct {
		name   string
		err    error
		ledger string
		code   int
	}{
		{"timeout", &meta.GraphError{}, "uncertain", 0},
		{"HTTP 5xx", &meta.GraphError{HTTPStatus: 502}, "uncertain", 0},
		{"code 10 permission", &meta.GraphError{HTTPStatus: 400, Code: 10}, "failed", 10},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := New(t)
			acct := w.Account("acct")
			wf, media := w.Reel(acct, ReelOpts{Steps: steps})
			w.Meta.Script(metafake.KindPublicReply, "ann", c.err)
			comment := w.Comment(acct, media, "ann", "link")
			w.RunFor(time.Minute)

			greetings := w.callsOf(metafake.KindPrivateReply)
			if len(w.callsOf(metafake.KindPublicReply)) != 1 || len(greetings) != 1 || greetings[0].CommentID != comment {
				t.Fatalf("calls = %+v, want one public reply then the greeting as a private reply", w.Meta.Calls())
			}
			run := w.RunOf(wf, "ann")
			if run.State != model.StateWaiting || run.Step != model.StepGreeting {
				t.Fatalf("run = %s on %s, want Waiting on greeting", run.State, run.Step)
			}
			l := w.Ledger(run.ID)
			if len(l) != 2 || l[1].Step != model.StepPublicReply || l[1].State != c.ledger || l[1].Code != c.code ||
				l[0].Step != model.StepGreeting || l[0].State != "sent" {
				t.Fatalf("ledger = %+v, want public_reply %s (code %d) and greeting sent", l, c.ledger, c.code)
			}
		})
	}

	t.Run("code 190 still pauses the account and fails the run", func(t *testing.T) {
		w := New(t)
		acct := w.Account("acct")
		wf, media := w.Reel(acct, ReelOpts{Steps: steps})
		w.Meta.Script(metafake.KindPublicReply, "ann", &meta.GraphError{HTTPStatus: 400, Code: 190})
		w.Comment(acct, media, "ann", "link")
		w.RunFor(time.Minute)

		if n := len(w.callsOf(metafake.KindPrivateReply)); n != 0 {
			t.Fatalf("greetings sent = %d, want 0", n)
		}
		run := w.RunOf(wf, "ann")
		if run.State != model.StateFailed || run.Step != model.StepPublicReply {
			t.Fatalf("run = %s on %s, want Failed on public_reply", run.State, run.Step)
		}
		var paused time.Time
		if err := w.Pool.QueryRow(w.Ctx, `SELECT paused_until FROM rate_buckets
			WHERE ig_account_id = $1 AND limit_kind = 'all'`, acct).Scan(&paused); err != nil || !paused.After(w.Clock.Now().AddDate(1, 0, 0)) {
			t.Fatalf("all paused_until = %v (err %v), want until reconnect", paused, err)
		}
	})
}
