package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/model"
)

// Apply applies a step's Outcome to r (design §8.4 Outcomes, plus
// ResendGreeting from the delivery check). The caller holds the run row lock;
// r is in Calling. Every outcome first writes the step's run_steps row at the
// current attempt (R25d), then changes the run. Throttle, PauseAccount, Retry
// and Check also write a run_events row, which keeps every code even when one
// attempt is throttled twice. A Retry after MaxRetries retries of this step
// becomes Fail with the call's code (R46). Uncertain and Fail end the run, except on the best-effort
// public reply, which moves on (R44).
func Apply(ctx context.Context, tx pgx.Tx, clk clock.Clock, r *model.Run, o model.Outcome) error {
	now := clk.Now()
	rec := func(state string) error { return record(ctx, tx, r, r.Step, state, o, now) }
	if o.Kind == "Uncertain" {
		// The step's own retry setting: send again although Meta does not
		// refuse duplicates (the person may get the message twice).
		if want := OptionsFor(r.Steps, r.Step).Retries; want > 0 {
			n, err := stepRetries(ctx, tx, r)
			if err != nil {
				return err
			}
			if n < want {
				o.Kind = "Retry"
			}
		}
	}
	if o.Kind == "Retry" {
		n, err := stepRetries(ctx, tx, r)
		if err != nil {
			return err
		}
		if n >= MaxRetries {
			o.Kind = "Fail"
		}
	}
	if r.Step == model.StepGreeting && r.LimitKind == model.LimitPrivateReply {
		paused, err := countRefusal(ctx, tx, r.IGAccountID, o, now)
		if err != nil {
			return err
		}
		if paused { // review item 3: a refusal spell; the run waits it out
			if err := rec("failed"); err != nil {
				return err
			}
			return setState(ctx, tx, r, model.StateQueued)
		}
	}
	if kind, ok := eventKinds[o.Kind]; ok {
		if err := event(ctx, tx, r, kind, o, now); err != nil {
			return err
		}
	}

	switch o.Kind {
	case "Next":
		if r.Step == model.StepDeliveryCheck {
			// Our greeting is in the conversation: the greeting was sent.
			if err := greetingSent(ctx, tx, r, now); err != nil {
				return err
			}
		}
		if err := rec("sent"); err != nil {
			return err
		}
		if Row(r.Step, r.LimitKind == model.LimitSendAPI).WaitsForTap {
			if _, err := tx.Exec(ctx, `UPDATE runs SET state = 'Waiting', button_sent_at = $2 WHERE id = $1`, r.ID, now); err != nil {
				return fmt.Errorf("outcome: run %d waiting: %w", r.ID, err)
			}
			r.State, r.ButtonSentAt = model.StateWaiting, &now
			return nil
		}
		return enterNext(ctx, tx, clk, r, o.Followed)

	case "Done":
		if err := rec("sent"); err != nil {
			return err
		}
		return markDone(ctx, tx, r)

	case "Skip":
		if err := rec("skipped"); err != nil {
			return err
		}
		// A skipped step moves past itself; a skipped follow ask does not
		// start another check.
		next, ok := NextStep(r.Steps, r.Step, nil)
		if !ok {
			return markDone(ctx, tx, r)
		}
		return Enqueue(ctx, tx, clk, r, next)

	case "Throttle":
		if err := rec("failed"); err != nil {
			return err
		}
		if err := PauseBucket(ctx, tx, clk, r.IGAccountID, r.LimitKind, o); err != nil {
			return err
		}
		return setState(ctx, tx, r, model.StateQueued)

	case "PauseAccount":
		if err := rec("failed"); err != nil {
			return err
		}
		if err := PauseBucket(ctx, tx, clk, r.IGAccountID, model.LimitAll, o); err != nil {
			return err
		}
		if o.Code == 190 { // R11: the token is bad; this run fails too
			return setState(ctx, tx, r, model.StateFailed)
		}
		return setState(ctx, tx, r, model.StateQueued)

	case "Retry":
		if err := rec("failed"); err != nil {
			return err
		}
		due := now.Add(retryBackoff(r.Attempt))
		if _, err := tx.Exec(ctx, `UPDATE runs SET state = 'Queued', attempt = attempt + 1, due_at = $2 WHERE id = $1`,
			r.ID, due); err != nil {
			return fmt.Errorf("outcome: retry run %d: %w", r.ID, err)
		}
		r.State, r.DueAt = model.StateQueued, due
		r.Attempt++
		return nil

	case "Check":
		if err := rec("uncertain"); err != nil {
			return err
		}
		if err := Enqueue(ctx, tx, clk, r, model.StepDeliveryCheck); err != nil {
			return err
		}
		due := now.Add(DeliveryCheckWait)
		if _, err := tx.Exec(ctx, `UPDATE runs SET due_at = $2 WHERE id = $1`, r.ID, due); err != nil {
			return fmt.Errorf("outcome: check run %d: %w", r.ID, err)
		}
		r.DueAt = due
		return nil

	case "ResendGreeting":
		if err := rec("sent"); err != nil { // the check itself worked
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE runs SET greeting_resent = true, attempt = attempt + 1 WHERE id = $1`, r.ID); err != nil {
			return fmt.Errorf("outcome: resend run %d: %w", r.ID, err)
		}
		r.GreetingResent = true
		r.Attempt++
		return Enqueue(ctx, tx, clk, r, model.StepGreeting)

	case "Uncertain", "Fail":
		state := "failed"
		if o.Kind == "Uncertain" {
			state = "uncertain"
		}
		if err := rec(state); err != nil {
			return err
		}
		if r.Step == model.StepPublicReply {
			// R44: the public reply is best-effort (design §8.6); its
			// failure is in the ledger and the run goes on, as Skip does.
			return enterNext(ctx, tx, clk, r, nil)
		}
		return setState(ctx, tx, r, model.StateFailed)
	}
	return fmt.Errorf("outcome: unknown kind %q for run %d", o.Kind, r.ID)
}

// PauseBucket raises paused_until for an account (R25b, design §8.6–8.7).
// Code 368 pauses the `all` row 24 h; code 190 pauses it until the account is
// reconnected; any other code is a throttle on kind's row: 90 s × 2^level,
// capped at 600 s, then level + 1; on private_reply it also cuts the ramp
// (rate halved, floor 100/h, held 24 h). A throttle on a bucket that is
// already paused changes nothing (R30). A pause never moves earlier.
func PauseBucket(ctx context.Context, tx pgx.Tx, clk clock.Clock, acct int64, kind model.LimitKind, o model.Outcome) error {
	now := clk.Now()
	var err error
	switch o.Code {
	case 368, 190:
		until := now.Add(Code368Pause)
		if o.Code == 190 {
			until = now.Add(AccountPauseUntilReconnect)
		}
		_, err = tx.Exec(ctx, `UPDATE rate_buckets SET paused_until = GREATEST(paused_until, $2)
			WHERE ig_account_id = $1 AND limit_kind = 'all'`, acct, until)
	default:
		// A throttle on the greeting bucket also cuts the ramp (design §8.6,
		// R28e): halve the rate (floor 100/h), restart the busy-hour count and
		// hold the rate for 24 h. Every throttle marks the hour not clean.
		// Only a throttle on an unpaused bucket counts (R30): calls already in
		// flight that return a throttle afterwards change nothing.
		_, err = tx.Exec(ctx, `UPDATE rate_buckets
			SET paused_until = GREATEST(paused_until, $3::timestamptz + make_interval(secs => LEAST($4 * power(2, backoff_level), $5))),
			    backoff_level = backoff_level + 1,
			    hour_throttled = true,
			    rate = CASE WHEN limit_kind = 'private_reply' THEN GREATEST($6, rate / 2) ELSE rate END,
			    busy_clean_hours = CASE WHEN limit_kind = 'private_reply' THEN 0 ELSE busy_clean_hours END,
			    ramp_hold_until = CASE WHEN limit_kind = 'private_reply' THEN $3::timestamptz + make_interval(secs => $7) ELSE ramp_hold_until END
			WHERE ig_account_id = $1 AND limit_kind = $2 AND (paused_until IS NULL OR paused_until <= $3)`,
			acct, kind, now, ThrottleBackoff.Seconds(), ThrottleBackoffMax.Seconds(),
			float64(PrivateReplyFloorHour), RampHoldAfterThrottle.Seconds())
	}
	if err != nil {
		return fmt.Errorf("outcome: pause %s for account %d: %w", kind, acct, err)
	}
	return nil
}

// ApplyDeadlineRule applies the last column of the step table (design §8.4)
// to a run whose deadline has passed: used by T4a and the sweeper. The
// caller holds the run row lock.
func ApplyDeadlineRule(ctx context.Context, tx pgx.Tx, clk clock.Clock, r *model.Run) error {
	now := clk.Now()
	if r.State == model.StateWaiting {
		return expire(ctx, tx, r, "deadline")
	}
	switch r.Step {
	case model.StepGreeting:
		if r.LimitKind == model.LimitSendAPI {
			// The window closed: back to the private-reply line, place kept,
			// while commented_at + 6.5 days is still ahead.
			if r.CommentedAt == nil {
				at, err := commentedAt(ctx, tx, r)
				if err != nil {
					return err
				}
				r.CommentedAt = at
			}
			if r.CommentedAt != nil && r.CommentedAt.Add(GreetingDeadline).After(now) {
				return Enqueue(ctx, tx, clk, r, model.StepGreeting)
			}
		}
		return expire(ctx, tx, r, "deadline")
	case model.StepDeliveryCheck:
		if err := record(ctx, tx, r, r.Step, "uncertain", model.Outcome{}, now); err != nil {
			return err
		}
		return setState(ctx, tx, r, model.StateFailed)
	case model.StepPublicReply, model.StepFollowCheck:
		next, err := lastColumn(ctx, tx, r, r.Step, now)
		if err != nil {
			return err
		}
		if next == "" {
			return markDone(ctx, tx, r)
		}
		return enterOrStop(ctx, tx, clk, r, next)
	}
	return expire(ctx, tx, r, "deadline") // follow ask, link
}

// retryBackoff is 30 s × 2^(attempt−1), capped at 10 min (R25c).
func retryBackoff(attempt int) time.Duration {
	d := RetryBackoff
	for i := 1; i < attempt && d < RetryBackoffMax; i++ {
		d *= 2
	}
	return min(d, RetryBackoffMax)
}

// stepRetries counts the retries of r's current step since the run last
// entered it (R46). Nothing stores when a step was entered, but a Retry is the
// only outcome that raises attempt and keeps the step, and every other way into
// a step (a T2 restart or re-send, a tap, a DM, ResendGreeting) also raises
// attempt without a retry row at the attempt it leaves. So the step's retries
// are the retry rows at attempts r.Attempt−1, r.Attempt−2, … with no gap.
func stepRetries(ctx context.Context, tx pgx.Tx, r *model.Run) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `WITH a AS (
			SELECT DISTINCT attempt FROM run_events
			WHERE run_id = $1 AND step = $2 AND kind = 'retry' AND attempt < $3)
		SELECT count(*) FROM a WHERE attempt > COALESCE(
			(SELECT max(g) FROM generate_series(1, $3 - 1) g WHERE g NOT IN (SELECT attempt FROM a)), 0)`,
		r.ID, r.Step, r.Attempt).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("outcome: retries of %s for run %d: %w", r.Step, r.ID, err)
	}
	return n, nil
}

// eventKinds maps the outcomes that leave a run_events row to their kind.
var eventKinds = map[string]string{
	"Throttle": "throttle", "PauseAccount": "pause_account", "Retry": "retry", "Check": "check",
}

// event writes a run_events row for r's current step and attempt.
func event(ctx context.Context, tx pgx.Tx, r *model.Run, kind string, o model.Outcome, now time.Time) error {
	if _, err := tx.Exec(ctx, `INSERT INTO run_events (run_id, step, attempt, kind, code, subcode, at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, r.ID, r.Step, r.Attempt, kind, o.Code, o.Subcode, now); err != nil {
		return fmt.Errorf("outcome: %s event for run %d: %w", kind, r.ID, err)
	}
	return nil
}

// record writes step's run_steps row at r's attempt. A row already there (a
// throttled call that is now retried at the same attempt) takes the new
// result.
func record(ctx context.Context, tx pgx.Tx, r *model.Run, step model.Step, state string, o model.Outcome, now time.Time) error {
	if _, err := tx.Exec(ctx, `INSERT INTO run_steps (run_id, step, attempt, state, meta_error_code, meta_error_subcode, done_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (run_id, step, attempt) DO UPDATE SET state = EXCLUDED.state,
			meta_error_code = EXCLUDED.meta_error_code, meta_error_subcode = EXCLUDED.meta_error_subcode,
			done_at = EXCLUDED.done_at`,
		r.ID, step, r.Attempt, state, o.Code, o.Subcode, now); err != nil {
		return fmt.Errorf("outcome: ledger %s for run %d: %w", step, r.ID, err)
	}
	return nil
}

// greetingSent marks the run's latest greeting row sent (the delivery check
// found it), or writes one at the current attempt if there is none.
func greetingSent(ctx context.Context, tx pgx.Tx, r *model.Run, now time.Time) error {
	tag, err := tx.Exec(ctx, `UPDATE run_steps SET state = 'sent', meta_error_code = 0, meta_error_subcode = 0, done_at = $2
		WHERE run_id = $1 AND step = 'greeting'
		AND attempt = (SELECT max(attempt) FROM run_steps WHERE run_id = $1 AND step = 'greeting')`, r.ID, now)
	if err != nil {
		return fmt.Errorf("outcome: greeting sent for run %d: %w", r.ID, err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	return record(ctx, tx, r, model.StepGreeting, "sent", model.Outcome{}, now)
}

// enterNext enqueues the step after r's (followed decides after the follow
// check), or marks the run Done.
func enterNext(ctx context.Context, tx pgx.Tx, clk clock.Clock, r *model.Run, followed *bool) error {
	next, ok, err := nextFor(ctx, tx, r, r.Step, followed)
	if err != nil {
		return err
	}
	if !ok {
		return markDone(ctx, tx, r)
	}
	return enterOrStop(ctx, tx, clk, r, next)
}

func setState(ctx context.Context, tx pgx.Tx, r *model.Run, state model.State) error {
	if _, err := tx.Exec(ctx, `UPDATE runs SET state = $2 WHERE id = $1`, r.ID, state); err != nil {
		return fmt.Errorf("outcome: run %d %s: %w", r.ID, state, err)
	}
	r.State = state
	return nil
}

// expire ends the run Expired; by is "deadline", "unpublish" or "" (contact gone).
func expire(ctx context.Context, tx pgx.Tx, r *model.Run, by string) error {
	if _, err := tx.Exec(ctx, `UPDATE runs SET state = 'Expired', expired_by = $2 WHERE id = $1`, r.ID, by); err != nil {
		return fmt.Errorf("outcome: run %d expired: %w", r.ID, err)
	}
	r.State, r.ExpiredBy = model.StateExpired, by
	return nil
}
