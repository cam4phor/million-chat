package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/million-chat/mc/internal/actions"
	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/ingest"
	"github.com/million-chat/mc/internal/model"
)

// messageItem is one messaging item: a DM (message) or a button tap
// (postback). Echoes never get here (dropped in T1).
type messageItem struct {
	Sender struct {
		ID string `json:"id"`
	} `json:"sender"`
	Timestamp int64 `json:"timestamp"` // ms
	Message   *struct {
		Mid  string `json:"mid"`
		Text string `json:"text"`
	} `json:"message"`
	Postback *struct {
		Mid     string `json:"mid"`
		Payload string `json:"payload"`
	} `json:"postback"`
}

func (m messageItem) mid() string {
	switch {
	case m.Message != nil:
		return m.Message.Mid
	case m.Postback != nil:
		return m.Postback.Mid
	}
	return ""
}

// routeMessage applies §8.2 to a tap, picker tap or DM. The window is set
// to the event's own time + 23 h before advance runs (R19): on any DM, and on
// a tap or picker tap once it is accepted. The message's message_dedup row
// gets routed_at in the same transaction; a replayed job (routed_at already
// set) changes nothing.
func (w *RouteWorker) routeMessage(ctx context.Context, tx pgx.Tx, a ingest.RouteArgs) error {
	var m messageItem
	if err := json.Unmarshal(a.Entry, &m); err != nil || m.Sender.ID == "" || m.Timestamp == 0 || m.mid() == "" {
		return fmt.Errorf("route: message: bad entry: %v", err)
	}
	tag, err := tx.Exec(ctx, `UPDATE message_dedup SET routed_at = $2 WHERE mid = $1 AND routed_at IS NULL`,
		m.mid(), w.clk.Now())
	if err != nil {
		return fmt.Errorf("route: message %s: routed_at: %w", m.mid(), err)
	}
	if tag.RowsAffected() == 0 {
		// Either routed before, or retention removed the row (48 h) before a
		// retried job got here. Both change nothing; the log tells them apart.
		var seen bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM message_dedup WHERE mid = $1)`, m.mid()).Scan(&seen); err != nil {
			return fmt.Errorf("route: message %s: dedup row: %w", m.mid(), err)
		}
		if seen {
			slog.Info("route: message already routed", "mid", m.mid())
		} else {
			slog.Info("route: dedup row expired", "mid", m.mid())
		}
		return nil
	}
	var acctID int64
	if err := tx.QueryRow(ctx, `SELECT id FROM ig_accounts WHERE ig_user_id = $1`, a.AccountID).Scan(&acctID); err != nil {
		return fmt.Errorf("route: account %q: %w", a.AccountID, err)
	}
	ev := event{acctID: acctID, sender: m.Sender.ID, window: time.UnixMilli(m.Timestamp).UTC().Add(engine.WindowMargin)}
	switch {
	case m.Postback != nil && strings.HasPrefix(m.Postback.Payload, "r:"):
		return w.routeTap(ctx, tx, ev, m.Postback.Payload)
	case m.Postback != nil && strings.HasPrefix(m.Postback.Payload, "p:"):
		return w.routePickerTap(ctx, tx, ev, m.Postback.Payload)
	case m.Postback != nil:
		slog.Info("route: tap with unknown payload ignored", "payload", m.Postback.Payload)
		return nil
	case m.Message != nil:
		return w.routeDM(ctx, tx, ev, m.Message.Text)
	}
	return errors.New("route: message is neither message nor postback")
}

type event struct {
	acctID int64
	sender string
	window time.Time
}

// openWindow upserts the sender's contact and sets window_until (never moving
// it back, so a late route job cannot shorten it). It returns the contact id.
func openWindow(ctx context.Context, tx pgx.Tx, ev event) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `
		INSERT INTO contacts (ig_account_id, ig_user_id, window_until) VALUES ($1, $2, $3)
		ON CONFLICT (ig_account_id, ig_user_id)
		DO UPDATE SET window_until = GREATEST(contacts.window_until, EXCLUDED.window_until)
		RETURNING id`, ev.acctID, ev.sender, ev.window).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("route: window: %w", err)
	}
	return id, nil
}

// routeTap handles "r:<run_id>:<step>". It is accepted only if the run's
// account is entry.id and the run's contact is sender.id.
func (w *RouteWorker) routeTap(ctx context.Context, tx pgx.Tx, ev event, payload string) error {
	parts := strings.SplitN(payload, ":", 3)
	if len(parts) != 3 {
		slog.Info("route: malformed tap payload", "payload", payload)
		return nil
	}
	runID, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		slog.Info("route: malformed tap payload", "payload", payload)
		return nil
	}
	r, err := engine.LockRun(ctx, tx, `id = $1`, runID)
	if errors.Is(err, pgx.ErrNoRows) {
		slog.Info("route: tap for a missing run", "run", runID)
		return nil
	}
	if err != nil {
		return fmt.Errorf("route: tap run %d: %w", runID, err)
	}
	var owner string
	if err := tx.QueryRow(ctx, `SELECT ig_user_id FROM contacts WHERE id = $1`, r.ContactID).Scan(&owner); err != nil {
		return fmt.Errorf("route: tap contact: %w", err)
	}
	if r.IGAccountID != ev.acctID || owner != ev.sender {
		slog.Info("route: tap rejected", "run", runID, "sender", ev.sender, "account", ev.acctID)
		return nil
	}
	if _, err := openWindow(ctx, tx, ev); err != nil {
		return err
	}
	_, err = engine.Advance(ctx, tx, w.clk, r, engine.Event{Kind: "tap", Step: model.Step(parts[2])})
	return err
}

// routePickerTap handles "p:<workflow_id>:<issued_unix>". It is accepted only
// if the workflow is on entry.id's account, the card was issued less than
// 23 h ago and the workflow is still active.
func (w *RouteWorker) routePickerTap(ctx context.Context, tx pgx.Tx, ev event, payload string) error {
	parts := strings.Split(payload, ":")
	if len(parts) != 3 {
		slog.Info("route: malformed picker payload", "payload", payload)
		return nil
	}
	wfID, err1 := strconv.ParseInt(parts[1], 10, 64)
	issuedUnix, err2 := strconv.ParseInt(parts[2], 10, 64)
	if err1 != nil || err2 != nil {
		slog.Info("route: malformed picker payload", "payload", payload)
		return nil
	}
	if age := w.clk.Now().Sub(time.Unix(issuedUnix, 0)); age >= engine.WindowMargin {
		slog.Info("route: picker card too old", "workflow", wfID, "age", age)
		return nil
	}
	var acctID int64
	var status string
	var steps []model.StepSpec
	err := tx.QueryRow(ctx, `SELECT ig_account_id, status, live_steps FROM workflows WHERE id = $1 FOR SHARE`, wfID).
		Scan(&acctID, &status, &steps)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (acctID != ev.acctID || status != "active")) {
		slog.Info("route: picker tap rejected", "workflow", wfID, "account", ev.acctID)
		return nil
	}
	if err != nil {
		return fmt.Errorf("route: picker workflow %d: %w", wfID, err)
	}
	contactID, err := openWindow(ctx, tx, ev)
	if err != nil {
		return err
	}
	return w.advanceReel(ctx, tx, ev.acctID, wfID, contactID, steps, "picker")
}

// routeDM opens the window, then matches the text against the DM keywords of
// the account's active reels: one → advance on that reel; several → a reel
// picker with the newest PickerMax.
func (w *RouteWorker) routeDM(ctx context.Context, tx pgx.Tx, ev event, text string) error {
	contactID, err := openWindow(ctx, tx, ev)
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT id, dm_keyword, live_steps FROM workflows
		WHERE ig_account_id = $1 AND status = 'active' AND dm_keyword <> ''
		ORDER BY published_at DESC NULLS LAST, id DESC FOR SHARE`, ev.acctID)
	if err != nil {
		return fmt.Errorf("route: dm workflows: %w", err)
	}
	type reel struct {
		id    int64
		steps []model.StepSpec
	}
	var matched []reel
	var r reel
	var keyword string
	if _, err := pgx.ForEachRow(rows, []any{&r.id, &keyword, &r.steps}, func() error {
		if MatchKeyword(text, []string{keyword}) {
			matched = append(matched, r)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("route: dm workflows: %w", err)
	}

	switch len(matched) {
	case 0:
		return nil
	case 1:
		return w.advanceReel(ctx, tx, ev.acctID, matched[0].id, contactID, matched[0].steps, "dm")
	}
	ids := make([]int64, 0, actions.PickerMax)
	for _, m := range matched[:min(len(matched), actions.PickerMax)] {
		ids = append(ids, m.id)
	}
	if _, err := w.riv.InsertTx(ctx, tx, actions.PickerArgs{AccountID: ev.acctID, IGUserID: ev.sender, WorkflowIDs: ids}, nil); err != nil {
		return fmt.Errorf("route: insert picker job: %w", err)
	}
	return nil
}

// advanceReel runs advance on the person's run for the reel, creating it with
// origin dm if missing.
func (w *RouteWorker) advanceReel(ctx context.Context, tx pgx.Tx, acctID, wfID, contactID int64, steps []model.StepSpec, kind string) error {
	r, err := lockRun(ctx, tx, wfID, contactID)
	if errors.Is(err, pgx.ErrNoRows) {
		return w.newDMRun(ctx, tx, acctID, wfID, contactID, steps)
	}
	if err != nil {
		return fmt.Errorf("route: run: %w", err)
	}
	_, err = engine.Advance(ctx, tx, w.clk, r, engine.Event{Kind: kind})
	return err
}

// newDMRun inserts a run with origin dm and no comment, copying the live
// steps, and enters the first step after the greeting. A greeting-only
// workflow has nothing after the greeting, so no run starts (R45) and a later
// comment still gets its greeting. A unique-key conflict (a concurrent route
// job) is returned so River retries.
func (w *RouteWorker) newDMRun(ctx context.Context, tx pgx.Tx, acctID, wfID, contactID int64, steps []model.StepSpec) error {
	now := w.clk.Now()
	if len(steps) == 0 {
		return fmt.Errorf("route: workflow %d has no live steps", wfID)
	}
	start, ok := engine.AfterGreeting(steps)
	if !ok {
		slog.Info("route: DM on a greeting-only workflow starts no run", "workflow", wfID, "contact", contactID)
		return nil
	}
	r := model.Run{
		WorkflowID: wfID, Steps: steps, IGAccountID: acctID, ContactID: contactID, Origin: "dm",
		State: model.StateQueued, Step: start, Attempt: 1, LimitKind: engine.Row(start, true).Bucket,
		CreatedAt: now, DueAt: now,
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO runs (workflow_id, steps, ig_account_id, contact_id, origin, state, step, attempt, limit_kind,
			created_at, due_at)
		VALUES ($1, $2, $3, $4, 'dm', $5, $6, 1, $7, $8, $8) RETURNING id`,
		wfID, steps, acctID, contactID, r.State, r.Step, r.LimitKind, now).Scan(&r.ID); err != nil {
		return fmt.Errorf("route: insert dm run: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE contacts SET last_run_at = $2 WHERE id = $1`, contactID, now); err != nil {
		return err
	}
	return engine.EnterAfterGreeting(ctx, tx, w.clk, &r)
}
