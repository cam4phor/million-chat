// Package actions holds one action per file (design §8.3). picker.go sends
// the reel picker (design §8.2).
package actions

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/meta"
)

// PickerMax is the most cards one reel picker carries (design §8.2).
const PickerMax = 10

// PickerArgs is the job that sends a reel picker to IGUserID. AccountID is
// ig_accounts.id; WorkflowIDs are the matching active reels, newest first.
type PickerArgs struct {
	AccountID   int64   `json:"account_id"`
	IGUserID    string  `json:"ig_user_id"`
	WorkflowIDs []int64 `json:"workflow_ids"`
}

func (PickerArgs) Kind() string { return "picker" }

// InsertOpts: queue "picker", one attempt. A Send API message with an unknown
// result is not retried (design §8.4 Outcomes); the person can DM again.
func (PickerArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: "picker", MaxAttempts: 1}
}

// PickerWorker sends one Send API message with a card per reel. Each card's
// button payload is "p:<workflow_id>:<issued_unix>".
type PickerWorker struct {
	river.WorkerDefaults[PickerArgs]
	pool *pgxpool.Pool
	meta meta.Meta
	clk  clock.Clock
}

func NewPickerWorker(pool *pgxpool.Pool, m meta.Meta, clk clock.Clock) *PickerWorker {
	return &PickerWorker{pool: pool, meta: m, clk: clk}
}

// Work sends the picker for the reels that are still active, in the order
// given (newest first, at most PickerMax). With none left it sends nothing.
func (w *PickerWorker) Work(ctx context.Context, job *river.Job[PickerArgs]) error {
	a := job.Args
	rows, err := w.pool.Query(ctx, `SELECT id, media_id FROM workflows
		WHERE id = ANY($1) AND ig_account_id = $2 AND status = 'active'`, a.WorkflowIDs, a.AccountID)
	if err != nil {
		return fmt.Errorf("picker: workflows: %w", err)
	}
	media := map[int64]string{}
	var id int64
	var mediaID string
	if _, err := pgx.ForEachRow(rows, []any{&id, &mediaID}, func() error {
		media[id] = mediaID
		return nil
	}); err != nil {
		return fmt.Errorf("picker: workflows: %w", err)
	}

	issued := w.clk.Now().Unix()
	var cards []meta.Card
	for _, wf := range a.WorkflowIDs {
		m, ok := media[wf]
		if !ok || len(cards) == PickerMax {
			continue
		}
		cards = append(cards, meta.Card{
			Title:   "Reel …" + suffix(m, 6),
			Buttons: []meta.Button{{Title: "Get the link", Payload: fmt.Sprintf("p:%d:%d", wf, issued)}},
		})
	}
	if len(cards) == 0 {
		return nil
	}
	if _, err := w.meta.SendDM(ctx, a.AccountID, a.IGUserID, meta.Message{Cards: cards}); err != nil {
		return fmt.Errorf("picker: send to %s: %w", a.IGUserID, err)
	}
	return nil
}

func suffix(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[len(r)-n:])
}
