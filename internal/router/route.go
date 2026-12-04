// Package router is T2 (design §8.1): the route job. It applies the §8.2
// routing rules to a stored comment (this file) or message (message.go), and
// enters the run's steps.
package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/ingest"
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/store"
)

// RouteWorker runs route jobs. riv inserts picker jobs in the route
// transaction.
type RouteWorker struct {
	river.WorkerDefaults[ingest.RouteArgs]
	pool *pgxpool.Pool
	clk  clock.Clock
	riv  *river.Client[pgx.Tx]
}

func NewRouteWorker(pool *pgxpool.Pool, clk clock.Clock, riv *river.Client[pgx.Tx]) *RouteWorker {
	return &RouteWorker{pool: pool, clk: clk, riv: riv}
}

// Work routes one job in one transaction. A unique-key conflict with a route
// job running at the same time is returned as an error so River retries.
func (w *RouteWorker) Work(ctx context.Context, job *river.Job[ingest.RouteArgs]) error {
	switch job.Args.Source {
	case "comment":
		return store.InTx(ctx, w.pool, func(tx pgx.Tx) error {
			return w.routeComment(ctx, tx, job.Args)
		})
	case "message":
		return store.InTx(ctx, w.pool, func(tx pgx.Tx) error {
			return w.routeMessage(ctx, tx, job.Args)
		})
	default:
		return fmt.Errorf("route: unknown source %q", job.Args.Source)
	}
}

type commentValue struct {
	From struct {
		ID       string `json:"id"`
		Username string `json:"username"`
	} `json:"from"`
}

func (w *RouteWorker) routeComment(ctx context.Context, tx pgx.Tx, a ingest.RouteArgs) error {
	now := w.clk.Now()
	var v commentValue
	if err := json.Unmarshal(a.Entry, &v); err != nil || v.From.ID == "" {
		return fmt.Errorf("route: comment %s: bad entry: %v", a.CommentID, err)
	}
	var acctID int64
	if err := tx.QueryRow(ctx, `SELECT id FROM ig_accounts WHERE ig_user_id = $1`, a.AccountID).Scan(&acctID); err != nil {
		return fmt.Errorf("route: account %q: %w", a.AccountID, err)
	}
	// R43: the comment row is locked, and a comment that already has an
	// outcome was routed by an earlier run of this job: a replay changes
	// nothing (the run may since have moved to a newer comment).
	var mediaID, text string
	var routed *string
	if err := tx.QueryRow(ctx, `SELECT media_id, text, outcome FROM comments WHERE comment_id = $1 FOR UPDATE`,
		a.CommentID).Scan(&mediaID, &text, &routed); err != nil {
		return fmt.Errorf("route: comment %s: %w", a.CommentID, err)
	}
	if routed != nil {
		slog.Info("route: comment already routed", "comment_id", a.CommentID, "outcome", *routed)
		return nil
	}
	setOutcome := func(outcome string) error { return w.setOutcome(ctx, tx, a.CommentID, outcome) }
	if v.From.ID == a.AccountID {
		return setOutcome("own")
	}

	var contactID int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO contacts (ig_account_id, ig_user_id, username) VALUES ($1, $2, $3)
		ON CONFLICT (ig_account_id, ig_user_id) DO UPDATE SET username = COALESCE(NULLIF(EXCLUDED.username, ''), contacts.username)
		RETURNING id`, acctID, v.From.ID, v.From.Username).Scan(&contactID); err != nil {
		return fmt.Errorf("route: contact: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE comments SET contact_id = $2 WHERE comment_id = $1`, a.CommentID, contactID); err != nil {
		return err
	}

	var wfID int64
	var status string
	var keywords []string
	var liveSteps []model.StepSpec
	err := tx.QueryRow(ctx, `SELECT id, status, keywords, live_steps FROM workflows
		WHERE ig_account_id = $1 AND media_id = $2 FOR SHARE`, acctID, mediaID).Scan(&wfID, &status, &keywords, &liveSteps)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (status == "unpublished" || status == "draft")) {
		return setOutcome("no_workflow")
	}
	if err != nil {
		return fmt.Errorf("route: workflow: %w", err)
	}
	if !MatchKeyword(text, keywords) {
		return setOutcome("no_keyword")
	}

	run, err := lockRun(ctx, tx, wfID, contactID)
	if errors.Is(err, pgx.ErrNoRows) {
		return w.newRun(ctx, tx, now, a.CommentID, wfID, acctID, contactID, liveSteps)
	}
	if err != nil {
		return fmt.Errorf("route: run: %w", err)
	}
	return w.repeat(ctx, tx, now, a.CommentID, run)
}

func lockRun(ctx context.Context, tx pgx.Tx, wfID, contactID int64) (*model.Run, error) {
	return engine.LockRun(ctx, tx, `workflow_id = $1 AND contact_id = $2`, wfID, contactID)
}

// newRun copies the workflow's live steps into a new run and enters the first
// step. A unique-key conflict (a concurrent route job) is returned.
func (w *RouteWorker) newRun(ctx context.Context, tx pgx.Tx, now time.Time, commentID string, wfID, acctID, contactID int64, steps []model.StepSpec) error {
	first, ok := engine.FirstStep(steps)
	if !ok {
		return fmt.Errorf("route: workflow %d has no live steps", wfID)
	}
	r := model.Run{
		WorkflowID: wfID, CommentID: &commentID, Steps: steps, IGAccountID: acctID, ContactID: contactID,
		Origin: "comment", State: model.StateQueued, Step: first, Attempt: 1,
		LimitKind: model.LimitPrivateReply, CreatedAt: now, DueAt: now,
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO runs (workflow_id, comment_id, steps, ig_account_id, contact_id, origin, state, step, attempt,
			limit_kind, created_at, due_at)
		VALUES ($1, $2, $3, $4, $5, 'comment', $6, $7, 1, $8, $9, $9) RETURNING id`,
		wfID, commentID, steps, acctID, contactID, r.State, first, r.LimitKind, now).Scan(&r.ID); err != nil {
		return fmt.Errorf("route: insert run: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE contacts SET last_run_at = $2 WHERE id = $1`, contactID, now); err != nil {
		return err
	}
	if err := engine.Enqueue(ctx, tx, w.clk, &r, first); err != nil {
		return err
	}
	return w.setOutcome(ctx, tx, commentID, "matched")
}

func (w *RouteWorker) setOutcome(ctx context.Context, tx pgx.Tx, commentID, outcome string) error {
	_, err := tx.Exec(ctx, `UPDATE comments SET outcome = $2 WHERE comment_id = $1`, commentID, outcome)
	return err
}

// repeat applies the unique-key branches of design §8.1 T2 to a run that
// already exists for this commenter and workflow. The run row is locked.
func (w *RouteWorker) repeat(ctx context.Context, tx pgx.Tx, now time.Time, commentID string, r *model.Run) error {
	switch {
	case r.CommentID != nil && *r.CommentID == commentID:
		// A retried route job: nothing changes.
		_, err := tx.Exec(ctx, `UPDATE comments SET outcome = 'matched' WHERE comment_id = $1 AND outcome IS NULL`, commentID)
		return err

	case (r.State == model.StateFailed || r.State == model.StateExpired) && r.ExpiredBy != "unpublish":
		sent, err := engine.LinkSent(ctx, tx, r.ID)
		if err != nil {
			return err
		}
		if sent {
			return w.setOutcome(ctx, tx, commentID, "repeat")
		}
		live, err := engine.LiveSteps(ctx, tx, r.WorkflowID) // R60
		if err != nil {
			return err
		}
		first, ok := engine.FirstStep(live)
		if !ok {
			return fmt.Errorf("route: run %d has no steps", r.ID)
		}
		if err := engine.SetSteps(ctx, tx, r, live); err != nil {
			return err
		}
		// R45: the restarted greeting may be re-sent once again.
		if _, err := tx.Exec(ctx, `UPDATE runs SET comment_id = $2, attempt = attempt + 1, expired_by = '',
			call_started_at = NULL, button_sent_at = NULL, greeting_resent = false, created_at = $3 WHERE id = $1`,
			r.ID, commentID, now); err != nil {
			return fmt.Errorf("route: restart run %d: %w", r.ID, err)
		}
		r.Attempt++
		r.ExpiredBy, r.CallStartedAt, r.ButtonSentAt, r.GreetingResent, r.CreatedAt = "", nil, nil, false, now // R18: back of the line
		if err := engine.Enqueue(ctx, tx, w.clk, r, first); err != nil {
			return err
		}
		return w.setOutcome(ctx, tx, commentID, "matched")

	case (r.State == model.StateQueued || r.State == model.StateHeld) &&
		r.Step == model.StepGreeting && r.LimitKind == model.LimitPrivateReply:
		// The deadline is computed from the comment's commented_at when the
		// step is dispatched, so pointing at the new comment gives a fresh
		// deadline; created_at and due_at keep the place in line.
		if _, err := tx.Exec(ctx, `UPDATE runs SET comment_id = $2 WHERE id = $1`, r.ID, commentID); err != nil {
			return fmt.Errorf("route: move run %d: %w", r.ID, err)
		}
		return w.setOutcome(ctx, tx, commentID, "repeat_moved")

	case r.State == model.StateWaiting && r.Step == model.StepGreeting && !r.GreetingResent &&
		r.ButtonSentAt != nil && !r.ButtonSentAt.After(now.Add(-engine.RepeatCommentResend)):
		if _, err := tx.Exec(ctx, `UPDATE runs SET comment_id = $2, greeting_resent = true, attempt = attempt + 1
			WHERE id = $1`, r.ID, commentID); err != nil {
			return fmt.Errorf("route: resend run %d: %w", r.ID, err)
		}
		r.Attempt++
		r.GreetingResent = true
		if err := engine.Enqueue(ctx, tx, w.clk, r, model.StepGreeting); err != nil {
			return err
		}
		return w.setOutcome(ctx, tx, commentID, "repeat_resent")
	}
	return w.setOutcome(ctx, tx, commentID, "repeat")
}
