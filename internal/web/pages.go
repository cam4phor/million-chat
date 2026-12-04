package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/model"
)

// The builder pages (design §9.6): account picker, reels grid, workflow
// editor with its phone preview, review and publish. Handlers only read the
// request, call the Service and pick a template; no business rules live here.

const (
	captionChars = 60
	idSuffixLen  = 6
	editorSlots  = 4
)

// stepKinds are the choices of an editor slot, in the order a workflow runs them.
var stepKinds = []kindOption{
	{"public_reply", "Public reply"}, {"greeting", "Greeting"}, {"follow_gate", "Follow gate"}, {"link", "Link"},
}

type kindOption struct{ Value, Label string }

// WorkflowStatuses returns the status of each workflow id in the workspace;
// ids outside it are left out. The reels grid shows it on each card.
func (svc *Service) WorkflowStatuses(ctx context.Context, ws int64, ids []int64) (map[int64]string, error) {
	out := map[int64]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := svc.d.Pool.Query(ctx, `SELECT w.id, w.status FROM workflows w JOIN ig_accounts a ON a.id = w.ig_account_id
		WHERE a.workspace_id = $1 AND w.id = ANY($2)`, ws, ids)
	if err != nil {
		return nil, fmt.Errorf("web: workflow statuses: %w", err)
	}
	var id int64
	var status string
	if _, err := pgx.ForEachRow(rows, []any{&id, &status}, func() error { out[id] = status; return nil }); err != nil {
		return nil, fmt.Errorf("web: workflow statuses: %w", err)
	}
	return out, nil
}

// registerPages adds the UI routes; AdminHandler calls it.
func (s *server) registerPages(mux *http.ServeMux) {
	s.registerLedgerPages(mux)
	mux.Handle("GET /{$}", s.page(http.HandlerFunc(s.home)))
	mux.Handle("GET /accounts/{id}/reels", s.page(http.HandlerFunc(s.reelsPage)))
	mux.Handle("POST /accounts/{id}/workflows", s.page(http.HandlerFunc(s.setUpWorkflow)))
	mux.Handle("GET /workflows/{id}/edit", s.page(http.HandlerFunc(s.editorPage)))
	mux.Handle("POST /workflows/{id}/edit", s.page(http.HandlerFunc(s.saveEditor)))
	mux.Handle("GET /workflows/{id}/review", s.page(http.HandlerFunc(s.reviewPage)))
	mux.Handle("POST /workflows/{id}/publish", s.page(s.changeAndReview(func(svc *Service, r *http.Request, ws, id int64) error {
		_, err := svc.PublishWorkflow(r.Context(), ws, id)
		return err
	})))
	for op, f := range map[string]func(*Service, context.Context, int64, int64) (string, error){
		"pause": (*Service).PauseWorkflow, "resume": (*Service).ResumeWorkflow, "unpublish": (*Service).UnpublishWorkflow,
	} {
		mux.Handle("POST /workflows/{id}/"+op, s.page(s.changeAndReview(func(svc *Service, r *http.Request, ws, id int64) error {
			_, err := f(svc, r.Context(), ws, id)
			return err
		})))
	}
}

func (s *server) notFound(w http.ResponseWriter, sess Session) {
	s.render(w, http.StatusNotFound, "notfound", pageData{Title: "Not found", CSRF: sess.CSRF, SignedIn: true})
}

// failure renders err as a page of its own: 404 for not found, 500 otherwise.
func (s *server) failure(w http.ResponseWriter, sess Session, what string, err error) {
	if errors.Is(err, ErrNotFound) {
		s.notFound(w, sess)
		return
	}
	slog.Error("web: "+what, "err", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

func pageID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil
}

// statusOf maps a service error shown on a page to its status code.
func statusOf(err error) int {
	var bad BadInputError
	var invalid ValidationError
	switch {
	case errors.As(err, &bad):
		return http.StatusBadRequest
	case errors.As(err, &invalid):
		return http.StatusUnprocessableEntity
	case errors.Is(err, ErrMetaUnavailable):
		return http.StatusBadGateway
	default:
		return http.StatusConflict
	}
}

// userMessage is the plain-words text of a service error, or "" for one that
// is not the person's to fix.
func userMessage(err error) string {
	var bad BadInputError
	var invalid ValidationError
	switch {
	case errors.As(err, &bad):
		return bad.Msg
	case errors.Is(err, ErrMetaUnavailable):
		return "Instagram didn't answer; try again in a moment"
	case errors.As(err, &invalid):
		msgs := make([]string, len(invalid.Problems))
		for i, p := range invalid.Problems {
			msgs[i] = p.Message
		}
		return strings.Join(msgs, "; ")
	case errors.Is(err, ErrNeedsPublish), errors.Is(err, ErrDuplicateReel):
		return err.Error()
	}
	return ""
}

// ---- home and reels ----

type accountView struct {
	AccountInfo
	ReelsURL string
}

func (s *server) home(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	accounts, err := s.svc.ListAccounts(r.Context(), sess.WorkspaceID)
	if err != nil {
		s.failure(w, sess, "home", err)
		return
	}
	views := make([]accountView, len(accounts))
	for i, a := range accounts {
		views[i] = accountView{a, "/accounts/" + strconv.FormatInt(a.ID, 10) + "/reels"}
	}
	s.render(w, http.StatusOK, "home", pageData{Title: "Accounts", CSRF: sess.CSRF, SignedIn: true, Data: views, Facebook: s.d.Pages != nil})
}

type reelCard struct {
	ID, Suffix, Excerpt, Date, Thumb, Permalink string
	WorkflowID                                  int64
	Status                                      string
}

type reelsView struct {
	AccountID int64
	Cards     []reelCard
	Next      string
}

func (s *server) reelsPage(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	acct, ok := pageID(r)
	if !ok {
		s.notFound(w, sess)
		return
	}
	s.showReels(w, r, sess, acct, http.StatusOK, "")
}

// showReels renders the grid; a non-empty notice (a refused Set up) is shown
// above it with status.
func (s *server) showReels(w http.ResponseWriter, r *http.Request, sess Session, acct int64, status int, notice string) {
	grid, err := s.svc.Reels(r.Context(), sess.WorkspaceID, acct, r.URL.Query().Get("after"))
	pd := pageData{Title: "Reels", CSRF: sess.CSRF, SignedIn: true, Error: notice}
	if err != nil {
		if msg := userMessage(err); msg != "" {
			pd.Error, pd.Data = msg, reelsView{AccountID: acct}
			s.render(w, statusOf(err), "reels", pd)
			return
		}
		s.failure(w, sess, "reels", err)
		return
	}
	ids := make([]int64, 0, len(grid.Workflows))
	for _, id := range grid.Workflows {
		ids = append(ids, id)
	}
	statuses, err := s.svc.WorkflowStatuses(r.Context(), sess.WorkspaceID, ids)
	if err != nil {
		s.failure(w, sess, "reels", err)
		return
	}
	v := reelsView{AccountID: acct, Next: grid.Next}
	for _, reel := range grid.Reels {
		c := reelCard{ID: reel.ID, Suffix: tail(reel.ID, idSuffixLen), Excerpt: excerpt(reel.Caption, captionChars),
			Date: reel.Timestamp.Format("2 Jan 2006"), Thumb: reel.ThumbnailURL, Permalink: reel.Permalink}
		if id, has := grid.Workflows[reel.ID]; has {
			c.WorkflowID, c.Status = id, statuses[id]
		}
		v.Cards = append(v.Cards, c)
	}
	pd.Data = v
	s.render(w, status, "reels", pd)
}

func excerpt(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

func tail(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[len(r)-n:])
}

func (s *server) setUpWorkflow(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	acct, ok := pageID(r)
	if !ok {
		s.notFound(w, sess)
		return
	}
	id, err := s.svc.CreateWorkflow(r.Context(), sess.WorkspaceID, acct, r.PostFormValue("media_id"))
	switch {
	case userMessage(err) != "":
		s.showReels(w, r, sess, acct, statusOf(err), userMessage(err))
	case err != nil:
		s.failure(w, sess, "set up workflow", err)
	default:
		http.Redirect(w, r, "/workflows/"+strconv.FormatInt(id, 10)+"/edit", http.StatusSeeOther)
	}
}

// ---- editor ----

// slotView is one of the editor's three action slots.
type slotView struct {
	N                                          int
	Kind                                       string
	Text, ButtonTitle, AskText, DoneTitle, URL string
	Retries                                    int    // sends again when the result is unknown
	MaxAsks                                    int    // follow gate: times to ask, at least 1
	IfNotFollowing                             string // follow gate: "stop" or "continue"
}

// stepConfig is the union of every step kind's config fields.
type stepConfig struct {
	Text        string `json:"text"`
	ButtonTitle string `json:"button_title"`
	AskText     string `json:"ask_text"`
	DoneTitle   string `json:"done_title"`
	URL         string `json:"url"`
	Retries     int    `json:"retries"`
	MaxAsks     int    `json:"max_asks"`
	IfNot       string `json:"if_not_following"`
}

func slotsFrom(steps []model.StepSpec) []slotView {
	slots := make([]slotView, editorSlots)
	for i := range slots {
		slots[i].N, slots[i].MaxAsks, slots[i].IfNotFollowing = i+1, 1, engine.IfNotFollowingStop
		if i >= len(steps) {
			continue
		}
		var c stepConfig
		_ = json.Unmarshal(steps[i].Config, &c)
		slots[i] = slotView{N: i + 1, Kind: steps[i].Kind, Text: c.Text, ButtonTitle: c.ButtonTitle, AskText: c.AskText, DoneTitle: c.DoneTitle, URL: c.URL,
			Retries: c.Retries, MaxAsks: max(1, c.MaxAsks), IfNotFollowing: ifNot(c.IfNot)}
	}
	return slots
}

// configFor keeps only the fields the kind uses.
func configFor(sl slotView) json.RawMessage {
	var v map[string]any
	switch sl.Kind {
	case "public_reply":
		v = map[string]any{"text": sl.Text}
	case "greeting":
		v = map[string]any{"text": sl.Text, "button_title": sl.ButtonTitle}
	case "follow_gate":
		v = map[string]any{"ask_text": sl.AskText, "done_title": sl.DoneTitle}
		if sl.MaxAsks != 1 {
			v["max_asks"] = sl.MaxAsks
		}
		if sl.IfNotFollowing == engine.IfNotFollowingContinue {
			v["if_not_following"] = engine.IfNotFollowingContinue
		}
	default:
		v = map[string]any{"text": sl.Text, "url": sl.URL}
	}
	if sl.Retries != 0 {
		v["retries"] = sl.Retries
	}
	b, _ := json.Marshal(v)
	return b
}

type editorView struct {
	Workflow  Workflow
	Keywords  string
	DMKeyword string
	Slots     []slotView
	Kinds     []kindOption
	Shared    []SharedRef
	Buttons   buttonsView
}

// buttonsView feeds the "statusButtons" template: Pause, Resume and Unpublish
// show only where the Service allows them.
type buttonsView struct {
	CSRF       string
	WorkflowID int64
	statusActions
}

// statusActions is which of the status buttons the Service allows (R56, R57).
type statusActions struct{ Pause, Resume, Unpublish bool }

func actionsFor(status string) statusActions {
	return statusActions{Pause: status == "active", Resume: status == "paused", Unpublish: status == "active" || status == "paused"}
}

func (s *server) editorData(csrf string, w Workflow, keywords, dm string, slots []slotView) editorView {
	return editorView{Workflow: w, Keywords: keywords, DMKeyword: dm, Slots: slots, Kinds: stepKinds, Shared: w.SharedDMKeyword,
		Buttons: buttonsView{csrf, w.ID, actionsFor(w.Status)}}
}

func (s *server) editorPage(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	id, ok := pageID(r)
	if !ok {
		s.notFound(w, sess)
		return
	}
	wf, err := s.svc.GetWorkflow(r.Context(), sess.WorkspaceID, id)
	if err != nil {
		s.failure(w, sess, "editor", err)
		return
	}
	v := s.editorData(sess.CSRF, wf, strings.Join(wf.Keywords, ", "), wf.DMKeyword, slotsFrom(wf.DraftSteps))
	s.render(w, http.StatusOK, "editor", pageData{Title: "Edit workflow", CSRF: sess.CSRF, SignedIn: true, Data: v})
}

// parseEditor reads the editor form into the draft it describes.
func parseEditor(r *http.Request) (DraftUpdate, string, []slotView) {
	var u DraftUpdate
	raw := r.PostFormValue("keywords")
	for _, k := range strings.Split(raw, ",") {
		if k = strings.TrimSpace(k); k != "" {
			u.Keywords = append(u.Keywords, k)
		}
	}
	u.DMKeyword = strings.TrimSpace(r.PostFormValue("dm_keyword"))
	slots := make([]slotView, editorSlots)
	for i := range slots {
		p := "step" + strconv.Itoa(i+1) + "_"
		slots[i] = slotView{N: i + 1, Kind: r.PostFormValue(p + "kind"), Text: r.PostFormValue(p + "text"),
			ButtonTitle: r.PostFormValue(p + "button_title"), AskText: r.PostFormValue(p + "ask_text"),
			DoneTitle: r.PostFormValue(p + "done_title"), URL: r.PostFormValue(p + "url"),
			Retries: formInt(r, p+"retries", 0), MaxAsks: formInt(r, p+"max_asks", 1),
			IfNotFollowing: ifNot(r.PostFormValue(p + "if_not_following"))}
		if slots[i].Kind != "" {
			u.DraftSteps = append(u.DraftSteps, model.StepSpec{Kind: slots[i].Kind, Config: configFor(slots[i])})
		}
	}
	return u, raw, slots
}

func (s *server) saveEditor(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	id, ok := pageID(r)
	if !ok {
		s.notFound(w, sess)
		return
	}
	u, raw, slots := parseEditor(r)
	err := s.svc.UpdateWorkflow(r.Context(), sess.WorkspaceID, id, u)
	if err == nil {
		http.Redirect(w, r, "/workflows/"+strconv.FormatInt(id, 10)+"/edit", http.StatusSeeOther)
		return
	}
	msg := userMessage(err)
	if msg == "" {
		s.failure(w, sess, "save workflow", err)
		return
	}
	wf, gerr := s.svc.GetWorkflow(r.Context(), sess.WorkspaceID, id)
	if gerr != nil {
		s.failure(w, sess, "save workflow", gerr)
		return
	}
	s.render(w, statusOf(err), "editor", pageData{Title: "Edit workflow", CSRF: sess.CSRF, SignedIn: true, Error: msg,
		Data: s.editorData(sess.CSRF, wf, raw, u.DMKeyword, slots)})
}

// ---- review and publish ----

// reviewRow is one line of the review: a part of the workflow, what it says
// and what is wrong with it.
type reviewRow struct {
	Label, Summary string
	Problems       []string
}

type reviewView struct {
	Workflow Workflow
	Rows     []reviewRow
	Errors   int
	Buttons  buttonsView
}

var kindLabel = map[string]string{"keywords": "Trigger", "dm_keyword": "DM keyword", "": "Whole workflow"}

func summarize(sl slotView) string {
	switch sl.Kind {
	case "greeting":
		return sl.Text + " [" + sl.ButtonTitle + "]"
	case "follow_gate":
		return sl.AskText + " [" + sl.DoneTitle + "]"
	case "link":
		return sl.Text + " " + sl.URL
	}
	return sl.Text
}

// buildReview lists the trigger, each draft step and the DM keyword with the
// problems validateDraft found for each; problems about a step that is not in
// the draft (add a link) get their own row.
func buildReview(csrf string, wf Workflow, problems []StepProblem) reviewView {
	by := map[string][]string{}
	for _, p := range problems {
		by[p.Step] = append(by[p.Step], p.Message)
	}
	take := func(key string) []string { ps := by[key]; delete(by, key); return ps }
	trigger := "any comment"
	if len(wf.Keywords) > 0 {
		trigger = strings.Join(wf.Keywords, ", ")
	}
	v := reviewView{Workflow: wf, Errors: len(problems), Buttons: buttonsView{csrf, wf.ID, actionsFor(wf.Status)}}
	v.Rows = append(v.Rows, reviewRow{Label: kindLabel["keywords"], Summary: trigger, Problems: take("keywords")})
	if wf.DMKeyword != "" || len(by["dm_keyword"]) > 0 {
		v.Rows = append(v.Rows, reviewRow{Label: kindLabel["dm_keyword"], Summary: wf.DMKeyword, Problems: take("dm_keyword")})
	}
	for i, sl := range slotsFrom(wf.DraftSteps)[:len(wf.DraftSteps)] {
		label := fmt.Sprintf("Action %d: %s", i+1, stepLabel[sl.Kind])
		v.Rows = append(v.Rows, reviewRow{Label: label, Summary: summarize(sl), Problems: take(sl.Kind)})
	}
	for _, k := range []string{"public_reply", "greeting", "follow_gate", "link", ""} {
		if ps := take(k); len(ps) > 0 {
			label := kindLabel[k]
			if k != "" {
				label = "Missing: " + stepLabel[k]
			}
			v.Rows = append(v.Rows, reviewRow{Label: label, Problems: ps})
		}
	}
	return v
}

func (s *server) review(ctx context.Context, w http.ResponseWriter, sess Session, status int, id int64, msg string, problems []StepProblem) {
	wf, err := s.svc.GetWorkflow(ctx, sess.WorkspaceID, id)
	if err != nil {
		s.failure(w, sess, "review", err)
		return
	}
	if problems == nil {
		problems = validateDraft(wf.DraftSteps, wf.Keywords, wf.DMKeyword)
	}
	s.render(w, status, "review", pageData{Title: "Review and publish", CSRF: sess.CSRF, SignedIn: true, Error: msg, Data: buildReview(sess.CSRF, wf, problems)})
}

func (s *server) reviewPage(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	id, ok := pageID(r)
	if !ok {
		s.notFound(w, sess)
		return
	}
	s.review(r.Context(), w, sess, http.StatusOK, id, "", nil)
}

// changeAndReview runs a publish/pause/resume/unpublish and redirects to the
// review page; a refusal is shown on that page in plain words.
func (s *server) changeAndReview(op func(*Service, *http.Request, int64, int64) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, _ := FromContext(r.Context())
		id, ok := pageID(r)
		if !ok {
			s.notFound(w, sess)
			return
		}
		err := op(s.svc, r, sess.WorkspaceID, id)
		var invalid ValidationError
		switch {
		case err == nil:
			http.Redirect(w, r, "/workflows/"+strconv.FormatInt(id, 10)+"/review", http.StatusSeeOther)
		case errors.As(err, &invalid):
			s.review(r.Context(), w, sess, http.StatusUnprocessableEntity, id, "Fix these before publishing.", invalid.Problems)
		case userMessage(err) != "":
			s.review(r.Context(), w, sess, statusOf(err), id, userMessage(err), nil)
		default:
			s.failure(w, sess, "workflow change", err)
		}
	})
}

// formInt reads a whole number field; blank or unreadable is def.
func formInt(r *http.Request, name string, def int) int {
	n, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue(name)))
	if err != nil {
		return def
	}
	return n
}

// ifNot is the follow gate ending: "continue" only when chosen, else "stop".
func ifNot(v string) string {
	if v == engine.IfNotFollowingContinue {
		return v
	}
	return engine.IfNotFollowingStop
}
