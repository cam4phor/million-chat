package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/store"
)

// The public reply side queue (review item 2, 6 Dec 2026). A public reply
// that cannot get a comment_reply slot within PublicReplySlot used to be
// skipped for good. Now the run moves on to its next step at once, so the
// first DM is not held back, and the reply waits in public_reply_queue. The
// dispatcher gives the queue the comment_reply slots that runs leave unused;
// PublicReplyLaterWorker makes the call and writes the run's public_reply
// ledger row.

// PublicReplyQueueMax is how long a queued public reply may wait. Older ones
// are dropped as skipped: a reply days after the comment is no use.
var PublicReplyQueueMax = 24 * time.Hour

// deferPublicReply puts r's public reply in the side queue. The caller moves
// the run on.
func deferPublicReply(ctx context.Context, tx pgx.Tx, r *model.Run, now time.Time) error {
	if _, err := tx.Exec(ctx, `INSERT INTO public_reply_queue (run_id, ig_account_id, attempt, queued_at)
		VALUES ($1, $2, $3, $4) ON CONFLICT (run_id) DO NOTHING`, r.ID, r.IGAccountID, r.Attempt, now); err != nil {
		return fmt.Errorf("public reply queue: run %d: %w", r.ID, err)
	}
	return nil
}

// PublicReplyLaterArgs is the job of one queued public reply. It shares the
// public_reply queue with the step jobs and runs once.
type PublicReplyLaterArgs struct {
	RunID int64 `json:"run_id"`
}

func (PublicReplyLaterArgs) Kind() string { return "public_reply_later" }
func (PublicReplyLaterArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: string(model.StepPublicReply), MaxAttempts: 1}
}

// ReleaseQueuedReplies is the dispatcher's part: up to n queued public replies
// of acct, oldest first, get dispatched_at = now and a job inserted in tx. It
// returns how many it released.
func ReleaseQueuedReplies(ctx context.Context, tx pgx.Tx, riv *river.Client[pgx.Tx], acct int64, now time.Time, n int) (int, error) {
	rows, err := tx.Query(ctx, `SELECT run_id FROM public_reply_queue
		WHERE ig_account_id = $1 AND dispatched_at IS NULL AND queued_at > $2
		ORDER BY queued_at, run_id LIMIT $3 FOR UPDATE SKIP LOCKED`, acct, now.Add(-PublicReplyQueueMax), n)
	if err != nil {
		return 0, fmt.Errorf("public reply queue: account %d: %w", acct, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return 0, fmt.Errorf("public reply queue: account %d: %w", acct, err)
	}
	for _, id := range ids {
		if _, err := tx.Exec(ctx, `UPDATE public_reply_queue SET dispatched_at = $2 WHERE run_id = $1`, id, now); err != nil {
			return 0, fmt.Errorf("public reply queue: run %d: %w", id, err)
		}
		if _, err := riv.InsertTx(ctx, tx, PublicReplyLaterArgs{RunID: id}, nil); err != nil {
			return 0, fmt.Errorf("public reply queue: job for run %d: %w", id, err)
		}
	}
	return len(ids), nil
}

// SweepQueuedReplies ends queued public replies that can no longer go: a
// reply waiting longer than PublicReplyQueueMax is recorded skipped, and one
// whose job was dispatched before stuck but never finished is recorded
// uncertain (it may have been posted, so it is not sent again).
func SweepQueuedReplies(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock, stuck time.Time) error {
	now := clk.Now()
	return store.InTx(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			WITH gone AS (
				DELETE FROM public_reply_queue
				WHERE (dispatched_at IS NULL AND queued_at <= $1) OR dispatched_at < $2
				RETURNING run_id, attempt, dispatched_at
			)
			INSERT INTO run_steps (run_id, step, attempt, state, done_at)
			SELECT run_id, 'public_reply', attempt, CASE WHEN dispatched_at IS NULL THEN 'skipped' ELSE 'uncertain' END, $3
			FROM gone
			ON CONFLICT (run_id, step, attempt) DO NOTHING`, now.Add(-PublicReplyQueueMax), stuck, now)
		if err != nil {
			return fmt.Errorf("public reply queue: sweep: %w", err)
		}
		return nil
	})
}

// PublicReplyLaterWorker posts one queued public reply and records it.
type PublicReplyLaterWorker struct {
	river.WorkerDefaults[PublicReplyLaterArgs]
	pool    *pgxpool.Pool
	clk     clock.Clock
	actions Actions
}

func NewPublicReplyLaterWorker(pool *pgxpool.Pool, clk clock.Clock, actions Actions) *PublicReplyLaterWorker {
	return &PublicReplyLaterWorker{pool: pool, clk: clk, actions: actions}
}

func (w *PublicReplyLaterWorker) Work(ctx context.Context, job *river.Job[PublicReplyLaterArgs]) error {
	var r model.Run
	err := w.pool.QueryRow(ctx, `SELECT r.id, r.workflow_id, r.comment_id, r.steps, r.ig_account_id, r.contact_id, q.attempt
		FROM public_reply_queue q JOIN runs r ON r.id = q.run_id
		WHERE q.run_id = $1 AND q.dispatched_at IS NOT NULL`, job.Args.RunID).Scan(
		&r.ID, &r.WorkflowID, &r.CommentID, &r.Steps, &r.IGAccountID, &r.ContactID, &r.Attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // the run was deleted, or the sweeper ended the reply
	}
	if err != nil {
		return fmt.Errorf("public reply queue: load run %d: %w", job.Args.RunID, err)
	}
	r.Step, r.LimitKind = model.StepPublicReply, model.LimitCommentReply
	var cfg []byte
	for _, s := range r.Steps {
		if s.Kind == string(model.StepPublicReply) {
			cfg = s.Config
			break
		}
	}

	callCtx, cancel := context.WithTimeout(ctx, MetaCallDeadline)
	o := w.actions(model.StepPublicReply).Run(callCtx, &r, cfg)
	cancel()

	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), FinishTimeout)
	defer cancel()
	return store.InTx(finishCtx, w.pool, func(tx pgx.Tx) error {
		now := w.clk.Now()
		requeue := func() error {
			_, err := tx.Exec(finishCtx, `UPDATE public_reply_queue SET dispatched_at = NULL WHERE run_id = $1`, r.ID)
			return err
		}
		state := "failed"
		switch o.Kind {
		case "Throttle":
			if err := PauseBucket(finishCtx, tx, w.clk, r.IGAccountID, model.LimitCommentReply, o); err != nil {
				return err
			}
			return requeue()
		case "PauseAccount":
			if err := PauseBucket(finishCtx, tx, w.clk, r.IGAccountID, model.LimitAll, o); err != nil {
				return err
			}
			if o.Code != 190 {
				return requeue()
			}
		case "Next", "Done":
			state = "sent"
		case "Uncertain":
			state = "uncertain"
		}
		if err := record(finishCtx, tx, &r, model.StepPublicReply, state, o, now); err != nil {
			return err
		}
		if _, err := tx.Exec(finishCtx, `DELETE FROM public_reply_queue WHERE run_id = $1`, r.ID); err != nil {
			return fmt.Errorf("public reply queue: done run %d: %w", r.ID, err)
		}
		return nil
	})
}
