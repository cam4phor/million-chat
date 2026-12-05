package dispatch

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/store"
)

// release is steps 2–4 of §8.6 for one bucket, in one transaction: lock the
// bucket row, work out how many runs may go now (rate and share, R28a–b),
// release them in arrival order and move next_slot by the number released.
func release(ctx context.Context, pool *pgxpool.Pool, clk clock.Clock, riv *river.Client[pgx.Tx], b bucketKey, share int) error {
	return store.InTx(ctx, pool, func(tx pgx.Tx) error {
		now := clk.Now()
		var rate float64
		var nextSlot time.Time
		var paused bool
		err := tx.QueryRow(ctx, `SELECT b.rate, b.next_slot, EXISTS (SELECT 1 FROM rate_buckets p
				WHERE p.ig_account_id = b.ig_account_id AND p.limit_kind IN (b.limit_kind, 'all') AND p.paused_until > $3)
			FROM rate_buckets b WHERE b.ig_account_id = $1 AND b.limit_kind = $2 FOR UPDATE OF b`,
			b.acct, b.kind, now).Scan(&rate, &nextSlot, &paused)
		if err != nil {
			return fmt.Errorf("dispatch: lock bucket %d/%s: %w", b.acct, b.kind, err)
		}
		if paused || rate <= 0 {
			return nil
		}
		var inFlight int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM runs
			WHERE ig_account_id = $1 AND state IN ('Dispatched', 'Calling')`, b.acct).Scan(&inFlight); err != nil {
			return fmt.Errorf("dispatch: calls in progress %d: %w", b.acct, err)
		}

		interval := time.Duration(float64(time.Hour) / rate)
		start, n := slots(nextSlot, now, interval, share-inFlight)
		released := 0
		if n > 0 {
			if released, err = releaseRuns(ctx, tx, riv, b, now, n); err != nil {
				return err
			}
		}
		if b.kind == model.LimitCommentReply && released < n {
			// Slots the runs left go to queued public replies (review item 2).
			k, err := engine.ReleaseQueuedReplies(ctx, tx, riv, b.acct, now, n-released)
			if err != nil {
				return err
			}
			released += k
		}
		if released > 0 {
			nextSlot = start.Add(time.Duration(released) * interval)
		}
		var backlog bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM runs WHERE ig_account_id = $1 AND limit_kind = $2
			AND state = 'Queued' AND due_at <= $3)`, b.acct, b.kind, now).Scan(&backlog); err != nil {
			return fmt.Errorf("dispatch: backlog %d/%s: %w", b.acct, b.kind, err)
		}
		if _, err := tx.Exec(ctx, `UPDATE rate_buckets SET next_slot = $3, hour_released = hour_released + $4,
				hour_backlog_left = hour_backlog_left OR $5
			WHERE ig_account_id = $1 AND limit_kind = $2`, b.acct, b.kind, nextSlot, released, backlog); err != nil {
			return fmt.Errorf("dispatch: save bucket %d/%s: %w", b.acct, b.kind, err)
		}
		return nil
	})
}

// slots returns where this tick's releases start and how many slots, at
// most limit, fall at or before now. Unused time is never saved up beyond one
// tick (design §8.6, R29): start = max(next_slot, now − 1 s), so an idle
// 200/h bucket releases one run and an idle 100/s bucket about 100.
func slots(nextSlot, now time.Time, interval time.Duration, limit int) (time.Time, int) {
	start := nextSlot
	if floor := now.Add(-TickLength); start.Before(floor) {
		start = floor
	}
	n := 0
	for s := start; n < limit && !s.After(now); s = s.Add(interval) {
		n++
	}
	return start, n
}

// candidate is a due Queued run with what engine.Deadline needs.
type candidate struct {
	run         model.Run
	windowUntil *time.Time
	commentedAt *time.Time
}

const candidateBatch = 100

// TickLength is how often the dispatcher ticks; it is also the most unused
// time a bucket may save up (R29).
const TickLength = time.Second

// releaseRuns sets up to n of the bucket's due Queued runs Dispatched, in
// created_at order, and inserts their step jobs in tx. It skips runs other
// transactions hold and runs whose step deadline has passed (the sweeper
// ends those). It returns how many it released.
func releaseRuns(ctx context.Context, tx pgx.Tx, riv *river.Client[pgx.Tx], b bucketKey, now time.Time, n int) (int, error) {
	released := 0
	var afterAt time.Time
	var afterID int64
	for released < n {
		rows, err := tx.Query(ctx, `
			SELECT r.id, r.step, r.attempt, r.state, r.limit_kind, r.due_at, r.button_sent_at, r.created_at,
			       c.window_until, cm.commented_at
			FROM runs r JOIN contacts c ON c.id = r.contact_id
			LEFT JOIN comments cm ON cm.comment_id = r.comment_id
			WHERE r.ig_account_id = $1 AND r.limit_kind = $2 AND r.state = 'Queued' AND r.due_at <= $3
			  AND (r.created_at, r.id) > ($4, $5)
			ORDER BY r.created_at, r.id
			LIMIT $6
			FOR UPDATE OF r SKIP LOCKED`, b.acct, b.kind, now, afterAt, afterID, candidateBatch)
		if err != nil {
			return released, fmt.Errorf("dispatch: runs of %d/%s: %w", b.acct, b.kind, err)
		}
		cands, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
			var c candidate
			err := row.Scan(&c.run.ID, &c.run.Step, &c.run.Attempt, &c.run.State, &c.run.LimitKind, &c.run.DueAt,
				&c.run.ButtonSentAt, &c.run.CreatedAt, &c.windowUntil, &c.commentedAt)
			return c, err
		})
		if err != nil {
			return released, fmt.Errorf("dispatch: runs of %d/%s: %w", b.acct, b.kind, err)
		}
		for _, c := range cands {
			if released == n {
				break
			}
			afterAt, afterID = c.run.CreatedAt, c.run.ID
			if !c.deadline().After(now) {
				continue
			}
			if _, err := tx.Exec(ctx, `UPDATE runs SET state = 'Dispatched', dispatched_at = $2 WHERE id = $1`, c.run.ID, now); err != nil {
				return released, fmt.Errorf("dispatch: run %d: %w", c.run.ID, err)
			}
			args := engine.ArgsFor(c.run.Step, engine.StepArgs{RunID: c.run.ID, Attempt: c.run.Attempt})
			if _, err := riv.InsertTx(ctx, tx, args, nil); err != nil {
				return released, fmt.Errorf("dispatch: step job for run %d: %w", c.run.ID, err)
			}
			released++
		}
		if len(cands) < candidateBatch {
			break
		}
	}
	return released, nil
}

// deadline is the run's step deadline, as T4a computes it.
func (c candidate) deadline() time.Time {
	var commentedAt time.Time
	if c.commentedAt != nil {
		commentedAt = *c.commentedAt
	}
	contact := model.Contact{WindowUntil: c.windowUntil}
	return engine.Deadline(c.run.Step, c.run, contact, commentedAt)
}
