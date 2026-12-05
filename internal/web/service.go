package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/model"
	"github.com/million-chat/mc/internal/store"
)

// Service holds the logic the JSON API and the HTML pages share; both are
// thin layers over it (plan P2). Every method that reads or changes
// workspace data takes the session's workspace id, and an account or
// workflow outside that workspace is ErrNotFound.
type Service struct {
	d Deps
}

// NewService returns the service over d.
func NewService(d Deps) *Service { return &Service{d: d} }

var (
	// ErrDuplicateReel: the reel already has a workflow (one per reel).
	ErrDuplicateReel = errors.New("this reel already has a workflow")
	// ErrNeedsPublish: pause, resume or unpublish on a draft (R56).
	ErrNeedsPublish = errors.New("publish this workflow first")
	// ErrMetaUnavailable: Instagram did not answer the reel list.
	ErrMetaUnavailable = errors.New("instagram did not answer")
)

// BadInputError is a request the service refuses; Msg is plain words.
type BadInputError struct{ Msg string }

func (e BadInputError) Error() string { return e.Msg }

// StepProblem is one thing wrong with a draft at publish. Step is the step's
// kind, "keywords" or "dm_keyword", or "" for the workflow as a whole.
type StepProblem struct {
	Step    string `json:"step"`
	Message string `json:"message"`
}

// ValidationError lists every problem a publish found (R21).
type ValidationError struct{ Problems []StepProblem }

func (e ValidationError) Error() string {
	return fmt.Sprintf("web: draft has %d problems", len(e.Problems))
}

// AccountInfo is one connected account as the API lists it.
type AccountInfo struct {
	ID               int64      `json:"id"`
	Username         string     `json:"username"`
	PictureURL       string     `json:"picture_url"`
	Status           string     `json:"status"`
	TokenExpiresAt   *time.Time `json:"token_expires_at"`
	LastSubscribedOK *time.Time `json:"last_subscribed_ok"`
	// PageName is the linked Facebook Page that DMs go out through; nil
	// when none is linked.
	PageName *string `json:"page_name"`
	// LoginKind is "instagram" or "facebook" (Facebook Login, Page token).
	LoginKind string `json:"login_kind"`
}

// ListAccounts returns the workspace's accounts, oldest first.
func (svc *Service) ListAccounts(ctx context.Context, ws int64) ([]AccountInfo, error) {
	rows, err := svc.d.Pool.Query(ctx, `SELECT id, username, picture_url, status, token_expires_at, last_subscribed_ok, page_name, login_kind
		FROM ig_accounts WHERE workspace_id = $1 ORDER BY id`, ws)
	if err != nil {
		return nil, fmt.Errorf("web: list accounts: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[AccountInfo])
	if err != nil {
		return nil, fmt.Errorf("web: list accounts: %w", err)
	}
	if out == nil {
		out = []AccountInfo{}
	}
	return out, nil
}

// ReelInfo is one reel of the picker grid.
type ReelInfo struct {
	ID           string    `json:"id"`
	Caption      string    `json:"caption"`
	MediaType    string    `json:"media_type"`
	ThumbnailURL string    `json:"thumbnail_url"`
	Permalink    string    `json:"permalink"`
	Timestamp    time.Time `json:"timestamp"`
}

// ReelGrid is one page of an account's reels. Workflows maps the media ids on
// the page that already have a workflow to its id.
type ReelGrid struct {
	Reels     []ReelInfo       `json:"reels"`
	Next      string           `json:"next"`
	Workflows map[string]int64 `json:"workflows"`
}

// Reels lists one page of the account's reels from Meta (no transaction is
// open during the call) and attaches the workflow ids with one query.
func (svc *Service) Reels(ctx context.Context, ws, acct int64, after string) (ReelGrid, error) {
	if err := svc.accountInWorkspace(ctx, ws, acct); err != nil {
		return ReelGrid{}, err
	}
	reels, next, err := svc.d.Accounts.ListReels(ctx, acct, after)
	if err != nil {
		slog.Error("web: list reels", "account", acct, "err", err)
		return ReelGrid{}, ErrMetaUnavailable
	}
	g := ReelGrid{Reels: make([]ReelInfo, 0, len(reels)), Next: next, Workflows: map[string]int64{}}
	ids := make([]string, 0, len(reels))
	for _, r := range reels {
		g.Reels = append(g.Reels, ReelInfo{ID: r.ID, Caption: r.Caption, MediaType: r.MediaType,
			ThumbnailURL: r.ThumbnailURL, Permalink: r.Permalink, Timestamp: r.Timestamp})
		ids = append(ids, r.ID)
	}
	rows, err := svc.d.Pool.Query(ctx, `SELECT media_id, id FROM workflows WHERE ig_account_id = $1 AND media_id = ANY($2)`, acct, ids)
	if err != nil {
		return ReelGrid{}, fmt.Errorf("web: reel workflows: %w", err)
	}
	var media string
	var id int64
	if _, err := pgx.ForEachRow(rows, []any{&media, &id}, func() error {
		g.Workflows[media] = id
		return nil
	}); err != nil {
		return ReelGrid{}, fmt.Errorf("web: reel workflows: %w", err)
	}
	return g, nil
}

func (svc *Service) accountInWorkspace(ctx context.Context, ws, acct int64) error {
	var one int
	err := svc.d.Pool.QueryRow(ctx, `SELECT 1 FROM ig_accounts WHERE id = $1 AND workspace_id = $2`, acct, ws).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("web: find account: %w", err)
	}
	return nil
}

// CreateWorkflow makes a draft workflow (status draft, published_at NULL; R56)
// on the account's reel. A second workflow on the same reel is
// ErrDuplicateReel.
func (svc *Service) CreateWorkflow(ctx context.Context, ws, acct int64, mediaID string) (int64, error) {
	mediaID = strings.TrimSpace(mediaID)
	if mediaID == "" {
		return 0, BadInputError{"pick a reel"}
	}
	if err := svc.accountInWorkspace(ctx, ws, acct); err != nil {
		return 0, err
	}
	var id int64
	err := svc.d.Pool.QueryRow(ctx, `INSERT INTO workflows (ig_account_id, media_id, status) VALUES ($1, $2, 'draft')
		ON CONFLICT (ig_account_id, media_id) DO NOTHING RETURNING id`, acct, mediaID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrDuplicateReel
	}
	if err != nil {
		return 0, fmt.Errorf("web: create workflow: %w", err)
	}
	return id, nil
}

// DraftUpdate is what the editor saves.
type DraftUpdate struct {
	DraftSteps []model.StepSpec `json:"draft_steps"`
	Keywords   []string         `json:"keywords"`
	DMKeyword  string           `json:"dm_keyword"`
}

// UpdateWorkflow saves the draft. Keywords and the DM keyword are trimmed and
// stored as given otherwise (matching ignores case); an empty keyword is
// refused. The steps are checked at publish, not here, so a half-made draft
// can be saved.
func (svc *Service) UpdateWorkflow(ctx context.Context, ws, id int64, u DraftUpdate) error {
	keywords := make([]string, 0, len(u.Keywords))
	for _, k := range u.Keywords {
		k = strings.TrimSpace(k)
		if k == "" {
			return BadInputError{"keywords can't be empty"}
		}
		keywords = append(keywords, k)
	}
	if u.DraftSteps == nil {
		u.DraftSteps = []model.StepSpec{}
	}
	steps, err := json.Marshal(u.DraftSteps)
	if err != nil {
		return BadInputError{"steps are not valid"}
	}
	tag, err := svc.d.Pool.Exec(ctx, `UPDATE workflows w SET draft_steps = $3::jsonb, keywords = $4, dm_keyword = $5
		FROM ig_accounts a WHERE w.id = $1 AND a.id = w.ig_account_id AND a.workspace_id = $2`,
		id, ws, string(steps), keywords, strings.TrimSpace(u.DMKeyword))
	if err != nil {
		return fmt.Errorf("web: update workflow %d: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SharedRef names another reel that answers the same DM keyword.
type SharedRef struct {
	WorkflowID int64  `json:"workflow_id"`
	MediaID    string `json:"media_id"`
}

// Workflow is a workflow as the editor reads it.
type Workflow struct {
	ID              int64            `json:"id"`
	AccountID       int64            `json:"account_id"`
	MediaID         string           `json:"media_id"`
	Status          string           `json:"status"`
	DraftSteps      []model.StepSpec `json:"draft_steps"`
	LiveSteps       []model.StepSpec `json:"live_steps"`
	Keywords        []string         `json:"keywords"`
	DMKeyword       string           `json:"dm_keyword"`
	PublishedAt     *time.Time       `json:"published_at"`
	SharedDMKeyword []SharedRef      `json:"shared_dm_keyword"`
}

// GetWorkflow returns the workflow and the other reels of its account whose
// DM keyword is the same (case-insensitively), so the editor can warn that a
// DM of that word opens a reel picker. Only active and paused workflows are
// listed: those are the ones a DM can pick (R59, §8.2).
func (svc *Service) GetWorkflow(ctx context.Context, ws, id int64) (Workflow, error) {
	w := Workflow{ID: id}
	err := svc.d.Pool.QueryRow(ctx, `SELECT w.ig_account_id, w.media_id, w.status, w.draft_steps, w.live_steps, w.keywords, w.dm_keyword, w.published_at
		FROM workflows w JOIN ig_accounts a ON a.id = w.ig_account_id WHERE w.id = $1 AND a.workspace_id = $2`, id, ws).
		Scan(&w.AccountID, &w.MediaID, &w.Status, &w.DraftSteps, &w.LiveSteps, &w.Keywords, &w.DMKeyword, &w.PublishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Workflow{}, ErrNotFound
	}
	if err != nil {
		return Workflow{}, fmt.Errorf("web: get workflow %d: %w", id, err)
	}
	w.SharedDMKeyword = []SharedRef{}
	if w.DMKeyword != "" {
		rows, err := svc.d.Pool.Query(ctx, `SELECT id, media_id FROM workflows
			WHERE ig_account_id = $1 AND id <> $2 AND status IN ('active', 'paused') AND lower(dm_keyword) = lower($3) ORDER BY id`,
			w.AccountID, id, w.DMKeyword)
		if err != nil {
			return Workflow{}, fmt.Errorf("web: shared dm keyword: %w", err)
		}
		if w.SharedDMKeyword, err = pgx.CollectRows(rows, pgx.RowToStructByPos[SharedRef]); err != nil {
			return Workflow{}, fmt.Errorf("web: shared dm keyword: %w", err)
		}
	}
	if w.DraftSteps == nil {
		w.DraftSteps = []model.StepSpec{}
	}
	if w.LiveSteps == nil {
		w.LiveSteps = []model.StepSpec{}
	}
	return w, nil
}

// PublishWorkflow validates the draft and, if it has no problems, copies it to
// live, sets published_at to now and moves a draft or unpublished workflow to active (R57: runs it expired by unpublish become expired by deadline, so a new comment restarts them; a paused one
// stays paused until the engine's Resume at the end, which also frees its Held
// runs; an active one stays active). Problems come back as ValidationError
// with every one found. Runs made earlier keep their own copy of the steps.
func (svc *Service) PublishWorkflow(ctx context.Context, ws, id int64) (time.Time, error) {
	now := svc.d.Clock.Now()
	var was string
	err := store.InTx(ctx, svc.d.Pool, func(tx pgx.Tx) error {
		var draft []model.StepSpec
		var keywords []string
		var dm string
		err := tx.QueryRow(ctx, `SELECT w.status, w.draft_steps, w.keywords, w.dm_keyword
			FROM workflows w JOIN ig_accounts a ON a.id = w.ig_account_id
			WHERE w.id = $1 AND a.workspace_id = $2 FOR UPDATE OF w`, id, ws).Scan(&was, &draft, &keywords, &dm)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock: %w", err)
		}
		if problems := validateDraft(draft, keywords, dm); len(problems) > 0 {
			return ValidationError{problems}
		}
		if _, err := tx.Exec(ctx, `UPDATE workflows SET live_steps = draft_steps, published_at = $2,
			status = CASE WHEN status IN ('draft', 'unpublished') THEN 'active' ELSE status END WHERE id = $1`, id, now); err != nil {
			return fmt.Errorf("go live: %w", err)
		}
		if was == "unpublished" { // R57
			return engine.ReopenUnpublishedRuns(ctx, tx, id)
		}
		return nil
	})
	if err != nil {
		var ve ValidationError
		if errors.Is(err, ErrNotFound) || errors.As(err, &ve) {
			return time.Time{}, err
		}
		return time.Time{}, fmt.Errorf("web: publish workflow %d: %w", id, err)
	}
	if was == "paused" {
		if err := engine.Resume(ctx, svc.d.Pool, svc.d.Clock, id); err != nil {
			return time.Time{}, fmt.Errorf("web: publish workflow %d: resume: %w", id, err)
		}
	}
	return now, nil
}

// PauseWorkflow, ResumeWorkflow and UnpublishWorkflow call the engine and
// return the workflow's status afterwards. A draft has nothing to change:
// ErrNeedsPublish.
func (svc *Service) PauseWorkflow(ctx context.Context, ws, id int64) (string, error) {
	return svc.change(ctx, ws, id, engine.Pause)
}

func (svc *Service) ResumeWorkflow(ctx context.Context, ws, id int64) (string, error) {
	return svc.change(ctx, ws, id, engine.Resume)
}

func (svc *Service) UnpublishWorkflow(ctx context.Context, ws, id int64) (string, error) {
	return svc.change(ctx, ws, id, engine.Unpublish)
}

func (svc *Service) change(ctx context.Context, ws, id int64, op func(context.Context, *pgxpool.Pool, clock.Clock, int64) error) (string, error) {
	status, err := svc.workflowStatus(ctx, ws, id)
	if err != nil {
		return "", err
	}
	if status == "draft" {
		return "", ErrNeedsPublish
	}
	if err := op(ctx, svc.d.Pool, svc.d.Clock, id); err != nil {
		return "", fmt.Errorf("web: change workflow %d: %w", id, err)
	}
	return svc.workflowStatus(ctx, ws, id)
}

func (svc *Service) workflowStatus(ctx context.Context, ws, id int64) (string, error) {
	var status string
	err := svc.d.Pool.QueryRow(ctx, `SELECT w.status FROM workflows w JOIN ig_accounts a ON a.id = w.ig_account_id
		WHERE w.id = $1 AND a.workspace_id = $2`, id, ws).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("web: workflow %d status: %w", id, err)
	}
	return status, nil
}

// The ledger, Replay, reset test commenter and the queue view (design §4.1
// items 8–12, §8.6).

// ledgerLimit is the most rows GET /api/runs and GET /api/comments return.
const ledgerLimit = 100

// dmFallbackAfter is the estimated wait past which the queue view suggests
// the DM fallback (design §3.2, §4.1 item 12).
const dmFallbackAfter = 24 * time.Hour

// webhookFresh is how recent last_subscribed_ok must be for webhook_ok.
const webhookFresh = 2 * time.Hour

// RunFilter selects ledger rows; a nil field does not filter. Before is a
// run id: only older runs (smaller ids) are listed, for the next page.
type RunFilter struct {
	Workflow, Contact, Before *int64
	State                     *string
}

// Ref is a contact as the ledger names it.
type Ref struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
}

// LedgerComment is the comment a run came from.
type LedgerComment struct {
	ID          string    `json:"id"`
	Text        string    `json:"text"`
	CommentedAt time.Time `json:"commented_at"`
	Outcome     *string   `json:"outcome"`
}

// LedgerStep is one run_steps row; ErrorText is its §8.7 code in plain words.
type LedgerStep struct {
	Step      string    `json:"step"`
	Attempt   int       `json:"attempt"`
	State     string    `json:"state"`
	ErrorText string    `json:"error_text"`
	At        time.Time `json:"at"`
}

// LedgerEvent is one run_events row.
type LedgerEvent struct {
	Kind string    `json:"kind"`
	Code int       `json:"code"`
	At   time.Time `json:"at"`
}

// LedgerRun is one row of the ledger. Place and EstimatedWaitS are set only
// for Queued and Held runs.
type LedgerRun struct {
	RunID          int64          `json:"run_id"`
	Contact        Ref            `json:"contact"`
	Comment        *LedgerComment `json:"comment"`
	State          string         `json:"state"`
	Step           string         `json:"step"`
	Place          *int64         `json:"place"`
	EstimatedWaitS *int64         `json:"estimated_wait_s"`
	Steps          []LedgerStep   `json:"steps"`
	Events         []LedgerEvent  `json:"events"`
}

var runStates = map[string]bool{"Queued": true, "Held": true, "Dispatched": true, "Calling": true,
	"Waiting": true, "Done": true, "Failed": true, "Expired": true}

// Runs is the ledger: at most 100 of the workspace's runs, newest first.
// A workflow or contact filter outside the workspace is ErrNotFound.
//
// A Queued or Held run's place in line is 1 + the Queued or Held runs of the
// same account and limit_kind ahead of it in arrival order (created_at, then
// id); its estimated wait is place × the seconds per release at the bucket's
// current rate (design §8.6: place in line ÷ rate).
func (svc *Service) Runs(ctx context.Context, ws int64, f RunFilter) ([]LedgerRun, error) {
	if f.State != nil && !runStates[*f.State] {
		return nil, BadInputError{"state must be a run state such as Queued or Failed"}
	}
	if f.Workflow != nil {
		if _, err := svc.workflowStatus(ctx, ws, *f.Workflow); err != nil {
			return nil, err
		}
	}
	if f.Contact != nil {
		if err := svc.contactInWorkspace(ctx, ws, *f.Contact); err != nil {
			return nil, err
		}
	}
	rows, err := svc.d.Pool.Query(ctx, `
		SELECT r.id, c.id, c.username, cm.comment_id, cm.text, cm.commented_at, cm.outcome, r.state, r.step,
			CASE WHEN r.state IN ('Queued', 'Held') THEN 1 + (SELECT count(*) FROM runs q
				WHERE q.ig_account_id = r.ig_account_id AND q.limit_kind = r.limit_kind
				AND q.state IN ('Queued', 'Held') AND (q.created_at, q.id) < (r.created_at, r.id)) END,
			b.rate
		FROM runs r
		JOIN ig_accounts a ON a.id = r.ig_account_id AND a.workspace_id = $1
		JOIN contacts c ON c.id = r.contact_id
		LEFT JOIN comments cm ON cm.comment_id = r.comment_id
		LEFT JOIN rate_buckets b ON b.ig_account_id = r.ig_account_id AND b.limit_kind = r.limit_kind
		WHERE ($2::bigint IS NULL OR r.workflow_id = $2) AND ($3::bigint IS NULL OR r.contact_id = $3)
			AND ($4::text IS NULL OR r.state = $4) AND ($5::bigint IS NULL OR r.id < $5)
		ORDER BY r.id DESC LIMIT $6`, ws, f.Workflow, f.Contact, f.State, f.Before, ledgerLimit)
	if err != nil {
		return nil, fmt.Errorf("web: ledger: %w", err)
	}
	out := []LedgerRun{}
	byID := map[int64]*LedgerRun{}
	var (
		lr              LedgerRun
		commentID, text *string
		commentedAt     *time.Time
		outcome         *string
		place           *int64
		rate            *float64
	)
	if _, err := pgx.ForEachRow(rows, []any{&lr.RunID, &lr.Contact.ID, &lr.Contact.Username, &commentID, &text,
		&commentedAt, &outcome, &lr.State, &lr.Step, &place, &rate}, func() error {
		row := lr
		row.Steps, row.Events = []LedgerStep{}, []LedgerEvent{}
		if commentID != nil {
			row.Comment = &LedgerComment{ID: *commentID, Text: *text, CommentedAt: *commentedAt, Outcome: outcome}
		}
		if place != nil {
			p := *place
			row.Place = &p
			if rate != nil && *rate > 0 {
				wait := waitSeconds(p, *rate)
				row.EstimatedWaitS = &wait
			}
		}
		out = append(out, row)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("web: ledger: %w", err)
	}
	ids := make([]int64, len(out))
	for i := range out {
		ids[i] = out[i].RunID
		byID[out[i].RunID] = &out[i]
	}
	if err := svc.ledgerSteps(ctx, ids, byID); err != nil {
		return nil, err
	}
	return out, nil
}

// waitSeconds is place × seconds per release at rate (per hour), rounded.
func waitSeconds(place int64, rate float64) int64 {
	return int64(math.Round(float64(place) * 3600 / rate))
}

// ledgerSteps fills the runs' steps and events, oldest first.
func (svc *Service) ledgerSteps(ctx context.Context, ids []int64, byID map[int64]*LedgerRun) error {
	rows, err := svc.d.Pool.Query(ctx, `SELECT run_id, step, attempt, state, meta_error_code, meta_error_subcode, done_at
		FROM run_steps WHERE run_id = ANY($1) ORDER BY run_id, attempt, done_at, step`, ids)
	if err != nil {
		return fmt.Errorf("web: ledger steps: %w", err)
	}
	var runID int64
	var s LedgerStep
	var code, subcode int
	if _, err := pgx.ForEachRow(rows, []any{&runID, &s.Step, &s.Attempt, &s.State, &code, &subcode, &s.At}, func() error {
		s.ErrorText = stepErrorText(s.State, code, subcode)
		byID[runID].Steps = append(byID[runID].Steps, s)
		return nil
	}); err != nil {
		return fmt.Errorf("web: ledger steps: %w", err)
	}
	rows, err = svc.d.Pool.Query(ctx, `SELECT run_id, kind, code, at FROM run_events WHERE run_id = ANY($1) ORDER BY run_id, id`, ids)
	if err != nil {
		return fmt.Errorf("web: ledger events: %w", err)
	}
	var e LedgerEvent
	if _, err := pgx.ForEachRow(rows, []any{&runID, &e.Kind, &e.Code, &e.At}, func() error {
		byID[runID].Events = append(byID[runID].Events, e)
		return nil
	}); err != nil {
		return fmt.Errorf("web: ledger events: %w", err)
	}
	return nil
}

// stepErrorText is what the ledger shows beside a step: the Meta error in
// plain words for a failed step (§8.7), "delivery uncertain", or "skipped
// (pace)" (§4.1 item 14).
func stepErrorText(state string, code, subcode int) string {
	switch state {
	case "failed":
		return meta.ErrorText(code, subcode)
	case "uncertain":
		return "delivery uncertain"
	case "skipped":
		return "skipped (pace)"
	}
	return ""
}

func (svc *Service) contactInWorkspace(ctx context.Context, ws, contact int64) error {
	var one int
	err := svc.d.Pool.QueryRow(ctx, `SELECT 1 FROM contacts c JOIN ig_accounts a ON a.id = c.ig_account_id
		WHERE c.id = $1 AND a.workspace_id = $2`, contact, ws).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("web: find contact: %w", err)
	}
	return nil
}

// CommentRow is one comment with its outcome (design §4.1 item 9). Outcome
// is null while the comment is not routed yet; WorkflowID is the workflow on
// the comment's reel, if any; RunID the run the comment started or moved.
type CommentRow struct {
	ID          string    `json:"id"`
	AccountID   int64     `json:"account_id"`
	MediaID     string    `json:"media_id"`
	WorkflowID  *int64    `json:"workflow_id"`
	RunID       *int64    `json:"run_id"`
	Contact     *Ref      `json:"contact"`
	Text        string    `json:"text"`
	CommentedAt time.Time `json:"commented_at"`
	Outcome     *string   `json:"outcome"`
}

// Comments lists at most 100 of the workspace's comments, newest first, with
// every outcome (no_workflow and repeat included). A workflow filter lists
// the comments on that workflow's reel; outside the workspace it is
// ErrNotFound.
func (svc *Service) Comments(ctx context.Context, ws int64, workflow *int64) ([]CommentRow, error) {
	if workflow != nil {
		if _, err := svc.workflowStatus(ctx, ws, *workflow); err != nil {
			return nil, err
		}
	}
	rows, err := svc.d.Pool.Query(ctx, `
		SELECT cm.comment_id, cm.ig_account_id, cm.media_id, w.id,
			(SELECT r.id FROM runs r WHERE r.workflow_id = w.id AND r.contact_id = cm.contact_id AND r.comment_id = cm.comment_id),
			ct.id, ct.username, cm.text, cm.commented_at, cm.outcome
		FROM comments cm
		JOIN ig_accounts a ON a.id = cm.ig_account_id AND a.workspace_id = $1
		LEFT JOIN workflows w ON w.ig_account_id = cm.ig_account_id AND w.media_id = cm.media_id
		LEFT JOIN contacts ct ON ct.id = cm.contact_id
		WHERE $2::bigint IS NULL OR w.id = $2
		ORDER BY cm.commented_at DESC, cm.comment_id DESC LIMIT $3`, ws, workflow, ledgerLimit)
	if err != nil {
		return nil, fmt.Errorf("web: comments: %w", err)
	}
	out := []CommentRow{}
	var c CommentRow
	var contactID *int64
	var username *string
	if _, err := pgx.ForEachRow(rows, []any{&c.ID, &c.AccountID, &c.MediaID, &c.WorkflowID, &c.RunID,
		&contactID, &username, &c.Text, &c.CommentedAt, &c.Outcome}, func() error {
		row := c
		if contactID != nil {
			row.Contact = &Ref{ID: *contactID, Username: *username}
		}
		out = append(out, row)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("web: comments: %w", err)
	}
	return out, nil
}

// RunState is a run's state after Replay.
type RunState struct {
	RunID   int64  `json:"run_id"`
	State   string `json:"state"`
	Step    string `json:"step"`
	Attempt int    `json:"attempt"`
}

// ReplayRun replays the workspace's run (engine.Replay). A run it cannot
// replay is engine.ErrNotReplayable.
func (svc *Service) ReplayRun(ctx context.Context, ws, id int64) (RunState, error) {
	if _, _, err := svc.runInWorkspace(ctx, ws, id); err != nil {
		return RunState{}, err
	}
	switch err := engine.Replay(ctx, svc.d.Pool, svc.d.Clock, id); {
	case errors.Is(err, engine.ErrNoRun):
		return RunState{}, ErrNotFound
	case errors.Is(err, engine.ErrNotReplayable):
		return RunState{}, err
	case err != nil:
		return RunState{}, fmt.Errorf("web: replay run %d: %w", id, err)
	}
	st := RunState{RunID: id}
	if err := svc.d.Pool.QueryRow(ctx, `SELECT state, step, attempt FROM runs WHERE id = $1`, id).
		Scan(&st.State, &st.Step, &st.Attempt); err != nil {
		return RunState{}, fmt.Errorf("web: replay run %d: read back: %w", id, err)
	}
	return st, nil
}

// ResetRun is "reset test commenter" on the workspace's run: its contact's
// run on its workflow is deleted (engine.ResetContact), unless a Meta call
// for it is in progress (engine.ErrCallInProgress).
func (svc *Service) ResetRun(ctx context.Context, ws, id int64) error {
	wf, contact, err := svc.runInWorkspace(ctx, ws, id)
	if err != nil {
		return err
	}
	switch err := engine.ResetContact(ctx, svc.d.Pool, ws, wf, contact); {
	case errors.Is(err, engine.ErrNoRun):
		return ErrNotFound
	case errors.Is(err, engine.ErrCallInProgress):
		return err
	case err != nil:
		return fmt.Errorf("web: reset run %d: %w", id, err)
	}
	return nil
}

// runInWorkspace returns the run's workflow and contact, or ErrNotFound.
func (svc *Service) runInWorkspace(ctx context.Context, ws, id int64) (workflow, contact int64, err error) {
	err = svc.d.Pool.QueryRow(ctx, `SELECT r.workflow_id, r.contact_id FROM runs r JOIN ig_accounts a ON a.id = r.ig_account_id
		WHERE r.id = $1 AND a.workspace_id = $2`, id, ws).Scan(&workflow, &contact)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, ErrNotFound
	}
	if err != nil {
		return 0, 0, fmt.Errorf("web: find run %d: %w", id, err)
	}
	return workflow, contact, nil
}

// Queue is one account's queue view (design §4.1 items 10 and 12).
type Queue struct {
	AccountID           int64      `json:"account_id"`
	Username            string     `json:"username"`
	Backlog             int64      `json:"backlog"`
	EstimatedWaitS      int64      `json:"estimated_wait_s"`
	GreetingRatePerHour float64    `json:"greeting_rate_per_hour"`
	CeilingPerHour      float64    `json:"ceiling_per_hour"`
	LastThrottleAt      *time.Time `json:"last_throttle_at"`
	SentLastHour        int64      `json:"sent_last_hour"`
	TokenExpiresAt      *time.Time `json:"token_expires_at"`
	WebhookOK           bool       `json:"webhook_ok"`
	PausedUntil         *time.Time `json:"paused_until"`
	DMFallbackSuggested bool       `json:"dm_fallback_suggested"`
}

// Queues returns the queue view of each of the workspace's accounts, oldest
// account first:
//   - backlog: its Queued and Held runs;
//   - estimated wait: that of the last greeting in line, i.e. the Queued and
//     Held runs on private_reply × the seconds per release at the greeting
//     rate (§8.6); past 24 h the DM fallback is suggested (§3.2);
//   - greeting rate and ceiling: the private_reply bucket;
//   - last throttle: the newest throttle event on a greeting (run_events has
//     no limit_kind; a greeting sent as a DM is rare);
//   - sent in the last hour: run_steps rows recorded sent on a step that
//     sends a message (the follow and delivery checks are reads);
//   - webhook_ok: last_subscribed_ok within 2 h;
//   - paused_until: a future pause on the account's all or private_reply row.
func (svc *Service) Queues(ctx context.Context, ws int64) ([]Queue, error) {
	now := svc.d.Clock.Now()
	rows, err := svc.d.Pool.Query(ctx, `
		SELECT a.id, a.username, a.token_expires_at, a.last_subscribed_ok,
			(SELECT count(*) FROM runs r WHERE r.ig_account_id = a.id AND r.state IN ('Queued', 'Held')),
			(SELECT count(*) FROM runs r WHERE r.ig_account_id = a.id AND r.limit_kind = 'private_reply'
				AND r.state IN ('Queued', 'Held')),
			COALESCE(pr.rate, 0), COALESCE(pr.ceiling, 0),
			(SELECT max(e.at) FROM run_events e JOIN runs r ON r.id = e.run_id
				WHERE r.ig_account_id = a.id AND e.kind = 'throttle' AND e.step = 'greeting'),
			(SELECT count(*) FROM run_steps s JOIN runs r ON r.id = s.run_id
				WHERE r.ig_account_id = a.id AND s.state = 'sent' AND s.done_at > $3
				AND s.step IN ('public_reply', 'greeting', 'follow_ask', 'link')),
			(SELECT max(p.paused_until) FROM rate_buckets p WHERE p.ig_account_id = a.id
				AND p.limit_kind IN ('all', 'private_reply') AND p.paused_until > $2)
		FROM ig_accounts a
		LEFT JOIN rate_buckets pr ON pr.ig_account_id = a.id AND pr.limit_kind = 'private_reply'
		WHERE a.workspace_id = $1 ORDER BY a.id`, ws, now, now.Add(-time.Hour))
	if err != nil {
		return nil, fmt.Errorf("web: queues: %w", err)
	}
	out := []Queue{}
	var q Queue
	var subscribedOK *time.Time
	var greetings int64
	if _, err := pgx.ForEachRow(rows, []any{&q.AccountID, &q.Username, &q.TokenExpiresAt, &subscribedOK, &q.Backlog,
		&greetings, &q.GreetingRatePerHour, &q.CeilingPerHour, &q.LastThrottleAt, &q.SentLastHour, &q.PausedUntil}, func() error {
		row := q
		row.EstimatedWaitS = 0
		if greetings > 0 && row.GreetingRatePerHour > 0 {
			row.EstimatedWaitS = waitSeconds(greetings, row.GreetingRatePerHour)
		}
		row.DMFallbackSuggested = time.Duration(row.EstimatedWaitS)*time.Second > dmFallbackAfter
		row.WebhookOK = subscribedOK != nil && !subscribedOK.Before(now.Add(-webhookFresh))
		out = append(out, row)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("web: queues: %w", err)
	}
	return out, nil
}

// Greeting ceiling bounds, per hour (rate_buckets.rate and ceiling are per hour).
const (
	minGreetingCeiling = 100
	maxGreetingCeiling = 750
)

// SetGreetingCeiling saves the account's greeting ceiling (the private_reply
// bucket). A current rate above the new ceiling is lowered to it in the same
// statement; a lower rate is never raised. An account outside workspace ws is
// ErrNotFound.
func (svc *Service) SetGreetingCeiling(ctx context.Context, ws, acct int64, ceiling int) error {
	if ceiling < minGreetingCeiling || ceiling > maxGreetingCeiling {
		return BadInputError{"The greeting ceiling must be between 100 and 750 per hour."}
	}
	if err := svc.accountInWorkspace(ctx, ws, acct); err != nil {
		return err
	}
	if _, err := svc.d.Pool.Exec(ctx, `UPDATE rate_buckets SET ceiling = $2, rate = LEAST(rate, $2)
		WHERE ig_account_id = $1 AND limit_kind = 'private_reply'`, acct, float64(ceiling)); err != nil {
		return fmt.Errorf("web: set ceiling: %w", err)
	}
	return nil
}

// ReplayableRuns says which of the runs Replay would accept now (the
// engine's rule), for showing the Replay button.
func (svc *Service) ReplayableRuns(ctx context.Context, runs []LedgerRun) (map[int64]bool, error) {
	out := map[int64]bool{}
	for _, r := range runs {
		if r.State != "Failed" && r.State != "Expired" {
			continue
		}
		ok, err := engine.CanReplay(ctx, svc.d.Pool, r.RunID)
		if err != nil {
			return nil, err
		}
		out[r.RunID] = ok
	}
	return out, nil
}

// DMKeywords maps each of the workspace's accounts to the DM keyword of its
// busiest active workflow (most runs), for the DM fallback text; accounts
// with no DM keyword are left out.
func (svc *Service) DMKeywords(ctx context.Context, ws int64) (map[int64]string, error) {
	rows, err := svc.d.Pool.Query(ctx, `SELECT DISTINCT ON (w.ig_account_id) w.ig_account_id, w.dm_keyword
		FROM workflows w JOIN ig_accounts a ON a.id = w.ig_account_id
		WHERE a.workspace_id = $1 AND w.status = 'active' AND w.dm_keyword <> ''
		ORDER BY w.ig_account_id, (SELECT count(*) FROM runs r WHERE r.workflow_id = w.id) DESC, w.id`, ws)
	if err != nil {
		return nil, fmt.Errorf("web: dm keywords: %w", err)
	}
	out := map[int64]string{}
	var acct int64
	var kw string
	if _, err := pgx.ForEachRow(rows, []any{&acct, &kw}, func() error { out[acct] = kw; return nil }); err != nil {
		return nil, fmt.Errorf("web: dm keywords: %w", err)
	}
	return out, nil
}
