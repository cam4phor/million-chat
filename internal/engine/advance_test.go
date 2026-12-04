package engine_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/store"
)

// runAt puts the fixture's run in state on step (limit_kind and expired_by as
// given, attempt 1) and reloads f.run from the row.
func (f *fixture) runAt(t *testing.T, state model.State, step model.Step, kind model.LimitKind, expiredBy string) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `UPDATE runs SET state=$2, step=$3, limit_kind=$4, expired_by=$5,
		button_sent_at=CASE WHEN $2='Waiting' THEN $6::timestamptz END,
		call_started_at=CASE WHEN $2='Calling' THEN $6::timestamptz END WHERE id=$1`,
		f.run.ID, state, step, kind, expiredBy, t0.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	f.run = f.load(t)
}

func (f *fixture) load(t *testing.T) model.Run {
	t.Helper()
	var r model.Run
	err := f.pool.QueryRow(context.Background(), `SELECT id, workflow_id, comment_id, steps, ig_account_id, contact_id,
		origin, state, step, attempt, greeting_resent, limit_kind, created_at, due_at, call_started_at, button_sent_at,
		expired_by FROM runs WHERE id=$1`, f.run.ID).Scan(&r.ID, &r.WorkflowID, &r.CommentID, &r.Steps, &r.IGAccountID,
		&r.ContactID, &r.Origin, &r.State, &r.Step, &r.Attempt, &r.GreetingResent, &r.LimitKind, &r.CreatedAt, &r.DueAt,
		&r.CallStartedAt, &r.ButtonSentAt, &r.ExpiredBy)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (f *fixture) advance(t *testing.T, ev engine.Event) bool {
	t.Helper()
	var changed bool
	err := store.InTx(context.Background(), f.pool, func(tx pgx.Tx) error {
		var err error
		changed, err = engine.Advance(context.Background(), tx, f.clk, &f.run, ev)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return changed
}

func (f *fixture) ledger(t *testing.T, step model.Step, attempt int) string {
	t.Helper()
	var st string
	err := f.pool.QueryRow(context.Background(), `SELECT state FROM run_steps WHERE run_id=$1 AND step=$2 AND attempt=$3`,
		f.run.ID, step, attempt).Scan(&st)
	if err == pgx.ErrNoRows {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func (f *fixture) addLedger(t *testing.T, step model.Step, attempt int, state string) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `INSERT INTO run_steps (run_id, step, attempt, state, done_at)
		VALUES ($1,$2,$3,$4,$5)`, f.run.ID, step, attempt, state, t0.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
}

var (
	tap    = func(s model.Step) engine.Event { return engine.Event{Kind: "tap", Step: s} }
	dm     = engine.Event{Kind: "dm"}
	picker = engine.Event{Kind: "picker"}
)

func TestAdvance_Table(t *testing.T) {
	open := t0.Add(23 * time.Hour)

	// Row 1: tap for step s = run.step in any listed state → s sent,
	// attempt + 1, next step entered.
	t.Run("row1 tap for the current step", func(t *testing.T) {
		for _, c := range []struct {
			state     model.State
			expiredBy string
		}{
			{model.StateQueued, ""}, {model.StateHeld, ""}, {model.StateDispatched, ""}, {model.StateCalling, ""},
			{model.StateWaiting, ""}, {model.StateFailed, ""}, {model.StateExpired, "deadline"},
		} {
			t.Run(string(c.state), func(t *testing.T) {
				f := newFixture(t, "active", &open, defaultSteps)
				f.runAt(t, c.state, model.StepGreeting, model.LimitPrivateReply, c.expiredBy)
				if c.state == model.StateWaiting || c.state == model.StateFailed {
					// A Waiting step already has its 'sent' row; a Failed one may say 'uncertain'.
					f.addLedger(t, model.StepGreeting, 1, map[model.State]string{model.StateWaiting: "sent", model.StateFailed: "uncertain"}[c.state])
				}
				if !f.advance(t, tap(model.StepGreeting)) {
					t.Fatal("changed = false, want true")
				}
				got := f.load(t)
				if got.State != model.StateQueued || got.Step != model.StepFollowCheck || got.Attempt != 2 ||
					got.ExpiredBy != "" || got.CallStartedAt != nil {
					t.Fatalf("run = %+v, want Queued on follow_check, attempt 2", got)
				}
				if st := f.ledger(t, model.StepGreeting, 1); st != "sent" {
					t.Fatalf("ledger greeting attempt 1 = %q, want sent", st)
				}
			})
		}
		t.Run("last step tapped is Done", func(t *testing.T) {
			f := newFixture(t, "active", &open, `[{"kind":"greeting"}]`)
			f.runAt(t, model.StateWaiting, model.StepGreeting, model.LimitPrivateReply, "")
			f.addLedger(t, model.StepGreeting, 1, "sent")
			if !f.advance(t, tap(model.StepGreeting)) {
				t.Fatal("changed = false")
			}
			if got := f.load(t); got.State != model.StateDone || got.Attempt != 2 {
				t.Fatalf("run = %+v, want Done", got)
			}
		})
		t.Run("paused workflow enters next step Held", func(t *testing.T) {
			f := newFixture(t, "paused", &open, defaultSteps)
			f.runAt(t, model.StateWaiting, model.StepGreeting, model.LimitPrivateReply, "")
			f.addLedger(t, model.StepGreeting, 1, "sent")
			f.advance(t, tap(model.StepGreeting))
			if got := f.load(t); got.State != model.StateHeld || got.Step != model.StepFollowCheck {
				t.Fatalf("run = %+v, want Held on follow_check", got)
			}
		})
	})

	// Row 2: DM keyword or picker tap, Queued/Held on the greeting, window
	// open → greeting moves to the Send API row, place kept.
	t.Run("row2 greeting in line moves to send_api", func(t *testing.T) {
		for _, c := range []struct {
			name   string
			status string
			state  model.State
			ev     engine.Event
		}{
			{"queued dm", "active", model.StateQueued, dm},
			{"queued picker", "active", model.StateQueued, picker},
			{"held dm", "paused", model.StateHeld, dm},
		} {
			t.Run(c.name, func(t *testing.T) {
				f := newFixture(t, c.status, &open, defaultSteps)
				f.runAt(t, c.state, model.StepGreeting, model.LimitPrivateReply, "")
				before := f.run
				if !f.advance(t, c.ev) {
					t.Fatal("changed = false")
				}
				got := f.load(t)
				if got.State != c.state || got.Step != model.StepGreeting || got.LimitKind != model.LimitSendAPI ||
					got.Attempt != 1 || !got.CreatedAt.Equal(before.CreatedAt) {
					t.Fatalf("run = %+v, want %s greeting send_api, place kept", got, c.state)
				}
			})
		}
		t.Run("window closed is no change", func(t *testing.T) {
			f := newFixture(t, "active", nil, defaultSteps)
			f.runAt(t, model.StateQueued, model.StepGreeting, model.LimitPrivateReply, "")
			if f.advance(t, dm) {
				t.Fatal("changed = true, want false")
			}
			if got := f.load(t); got.LimitKind != model.LimitPrivateReply {
				t.Fatalf("run = %+v", got)
			}
		})
	})

	// Row 3: DM keyword or picker tap, Waiting on step s → answers s, next step.
	t.Run("row3 waiting step answered", func(t *testing.T) {
		for _, c := range []struct {
			name       string
			step, want model.Step
			ev         engine.Event
		}{
			{"follow_ask dm", model.StepFollowAsk, model.StepFollowCheck, dm}, // a required gate checks again
			{"greeting picker", model.StepGreeting, model.StepFollowCheck, picker},
		} {
			t.Run(c.name, func(t *testing.T) {
				f := newFixture(t, "active", &open, defaultSteps)
				f.runAt(t, model.StateWaiting, c.step, model.LimitSendAPI, "")
				f.addLedger(t, c.step, 1, "sent")
				if !f.advance(t, c.ev) {
					t.Fatal("changed = false")
				}
				if got := f.load(t); got.State != model.StateQueued || got.Step != c.want {
					t.Fatalf("run = %+v, want Queued on %s", got, c.want)
				}
				if st := f.ledger(t, c.step, 1); st != "sent" {
					t.Fatalf("ledger %s = %q, want sent", c.step, st)
				}
			})
		}
	})

	// Row 4: DM keyword or picker tap, Failed or Expired (not by unpublish)
	// before the link → new attempt at the first step after the greeting.
	t.Run("row4 failed or expired restarts after greeting", func(t *testing.T) {
		for _, c := range []struct {
			name      string
			state     model.State
			step      model.Step
			expiredBy string
			ev        engine.Event
		}{
			{"failed on greeting dm", model.StateFailed, model.StepGreeting, "", dm},
			{"expired by deadline on link picker", model.StateExpired, model.StepLink, "deadline", picker},
		} {
			t.Run(c.name, func(t *testing.T) {
				f := newFixture(t, "active", &open, defaultSteps)
				f.runAt(t, c.state, c.step, model.LimitPrivateReply, c.expiredBy)
				if !f.advance(t, c.ev) {
					t.Fatal("changed = false")
				}
				got := f.load(t)
				if got.State != model.StateQueued || got.Step != model.StepFollowCheck || got.Attempt != 2 ||
					got.ExpiredBy != "" || !got.CreatedAt.Equal(t0) {
					t.Fatalf("run = %+v, want Queued on follow_check, attempt 2, back of the line", got)
				}
			})
		}
	})

	// Row 5: anything else → no change.
	t.Run("row5 no change", func(t *testing.T) {
		for _, c := range []struct {
			name      string
			state     model.State
			step      model.Step
			expiredBy string
			link      string // run_steps state for link, "" for none
			ev        engine.Event
		}{
			{"tap for another step", model.StateWaiting, model.StepFollowAsk, "", "", tap(model.StepGreeting)},
			{"tap on Done", model.StateDone, model.StepLink, "", "sent", tap(model.StepLink)},
			{"dm on Done", model.StateDone, model.StepLink, "", "sent", dm},
			{"dm after link sent", model.StateFailed, model.StepLink, "", "sent", dm},
			{"dm after link uncertain", model.StateFailed, model.StepLink, "", "uncertain", picker},
			{"dm during call", model.StateCalling, model.StepGreeting, "", "", dm},
			{"dm while dispatched", model.StateDispatched, model.StepGreeting, "", "", dm},
			{"dm while link queued", model.StateQueued, model.StepLink, "", "", dm},
			{"tap expired by unpublish", model.StateExpired, model.StepGreeting, "unpublish", "", tap(model.StepGreeting)},
			{"dm expired by unpublish", model.StateExpired, model.StepGreeting, "unpublish", "", dm},
		} {
			t.Run(c.name, func(t *testing.T) {
				f := newFixture(t, "active", &open, defaultSteps)
				f.runAt(t, c.state, c.step, model.LimitSendAPI, c.expiredBy)
				if c.link != "" {
					f.addLedger(t, model.StepLink, 1, c.link)
				}
				before := f.load(t)
				if f.advance(t, c.ev) {
					t.Fatal("changed = true, want false")
				}
				got := f.load(t)
				if got.State != before.State || got.Step != before.Step || got.Attempt != before.Attempt ||
					got.LimitKind != before.LimitKind || !got.DueAt.Equal(before.DueAt) {
					t.Fatalf("run changed: before %+v after %+v", before, got)
				}
			})
		}
	})
}

func TestAfterGreeting(t *testing.T) {
	for _, c := range []struct {
		specs string
		want  model.Step
		ok    bool
	}{
		{defaultSteps, model.StepFollowCheck, true},
		{`[{"kind":"public_reply"},{"kind":"greeting"},{"kind":"link"}]`, model.StepLink, true},
		{`[{"kind":"greeting"}]`, "", false},
	} {
		var specs []model.StepSpec
		if err := json.Unmarshal([]byte(c.specs), &specs); err != nil {
			t.Fatal(err)
		}
		got, ok := engine.AfterGreeting(specs)
		if got != c.want || ok != c.ok {
			t.Fatalf("AfterGreeting(%s) = %q %v, want %q %v", c.specs, got, ok, c.want, c.ok)
		}
	}
}
