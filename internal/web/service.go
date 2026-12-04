package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/million-chat/mc/internal/actions"
	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/engine"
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
	// ErrWasUnpublished: publish on an unpublished workflow (R56 lets only
	// draft, paused and active ones go live).
	ErrWasUnpublished = errors.New("this workflow was unpublished")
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
}

// ListAccounts returns the workspace's accounts, oldest first.
func (svc *Service) ListAccounts(ctx context.Context, ws int64) ([]AccountInfo, error) {
	rows, err := svc.d.Pool.Query(ctx, `SELECT id, username, picture_url, status, token_expires_at, last_subscribed_ok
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
// DM of that word opens a reel picker. Unpublished workflows no longer answer
// DMs and are not listed.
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
			WHERE ig_account_id = $1 AND id <> $2 AND status <> 'unpublished' AND lower(dm_keyword) = lower($3) ORDER BY id`,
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
// live, sets published_at to now and moves a draft to active (a paused one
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
		if was == "unpublished" {
			return ErrWasUnpublished
		}
		if problems := validateDraft(draft, keywords, dm); len(problems) > 0 {
			return ValidationError{problems}
		}
		if _, err := tx.Exec(ctx, `UPDATE workflows SET live_steps = draft_steps, published_at = $2,
			status = CASE WHEN status = 'draft' THEN 'active' ELSE status END WHERE id = $1`, id, now); err != nil {
			return fmt.Errorf("go live: %w", err)
		}
		return nil
	})
	if err != nil {
		var ve ValidationError
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrWasUnpublished) || errors.As(err, &ve) {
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

const (
	maxSteps        = 3
	maxKeywordChars = 30
	stepOrderHelp   = "steps go public reply, greeting, follow gate, link"
)

// stepOrder is the position each step kind may take; stepLabel is how its
// messages name it.
var (
	stepOrder = map[string]int{"public_reply": 0, "greeting": 1, "follow_gate": 2, "link": 3}
	stepLabel = map[string]string{"public_reply": "public reply", "greeting": "greeting", "follow_gate": "follow gate", "link": "link"}
)

// validateDraft is the publish check (R21). It returns every problem, not the
// first: workflow-level count, a missing greeting or link, then each step in
// order, then the keywords.
func validateDraft(steps []model.StepSpec, keywords []string, dmKeyword string) []StepProblem {
	var ps []StepProblem
	add := func(step, msg string) { ps = append(ps, StepProblem{step, msg}) }
	set := actions.New(nil)

	if len(steps) > maxSteps {
		add("", fmt.Sprintf("a workflow has at most %d steps", maxSteps))
	}
	has := map[string]bool{}
	for _, s := range steps {
		has[s.Kind] = true
	}
	if !has["greeting"] {
		add("greeting", "add a greeting")
	}
	if !has["link"] {
		add("link", "add a link")
	}
	prev := -1
	for _, s := range steps {
		act, ok := set.ForKind(s.Kind)
		if !ok {
			add(s.Kind, "unknown step type")
			continue
		}
		switch pos := stepOrder[s.Kind]; {
		case pos == prev:
			add(s.Kind, fmt.Sprintf("only one %s is allowed", stepLabel[s.Kind]))
		case pos < prev:
			add(s.Kind, fmt.Sprintf("%s is out of order: %s", stepLabel[s.Kind], stepOrderHelp))
		default:
			prev = pos
		}
		if err := act.Validate(s.Config); err != nil {
			add(s.Kind, err.Error())
		}
	}

	emptyKeyword := false
	for _, k := range keywords {
		switch {
		case k == "":
			emptyKeyword = true
		case strings.ContainsFunc(k, unicode.IsSpace):
			add("keywords", fmt.Sprintf("keyword %q can't contain spaces", k))
		case utf8.RuneCountInString(k) > maxKeywordChars:
			add("keywords", fmt.Sprintf("keyword %q is at most %d characters", k, maxKeywordChars))
		}
	}
	if emptyKeyword {
		add("keywords", "keywords can't be empty")
	}
	if strings.ContainsFunc(dmKeyword, unicode.IsSpace) {
		add("dm_keyword", "DM keyword must be a single word")
	}
	return ps
}
