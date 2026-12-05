package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/million-chat/mc/internal/engine"
)

// The second half of the builder UI (design §4.1 items 8-12, §9.6): the
// ledger with its Test run filter, Replay and Reset, the queue view and
// settings. Like pages.go, handlers only read the request, call the Service
// and pick a template.

const (
	resetBusyText = "A message is being sent right now. Try again in a minute."
	ceilingFormat = "ceiling" // the form field
)

func (s *server) registerLedgerPages(mux *http.ServeMux) {
	mux.Handle("GET /workflows/{id}/ledger", s.page(http.HandlerFunc(s.ledgerPage)))
	mux.Handle("POST /runs/{id}/replay", s.page(http.HandlerFunc(s.replayPage)))
	mux.Handle("POST /runs/{id}/reset", s.page(http.HandlerFunc(s.resetPage)))
	mux.Handle("GET /queues", s.page(http.HandlerFunc(s.queuesPage)))
	mux.Handle("GET /settings", s.page(http.HandlerFunc(s.settingsPage)))
	mux.Handle("POST /settings/accounts/{id}/ceiling", s.page(http.HandlerFunc(s.saveCeiling)))
	mux.Handle("POST /settings/accounts/{id}/disconnect", s.page(http.HandlerFunc(s.disconnectPage)))
}

// ---- ledger ----

var stepWords = map[string]string{"public_reply": "Public reply", "greeting": "Greeting", "follow_check": "Follow check",
	"follow_ask": "Follow gate", "delivery_check": "Delivery check", "link": "Link"}

// stepView is one action of a run in plain words.
type stepView struct{ Name, State string }

// ledgerRow is one comment of the workflow's reel with the run it started.
type ledgerRow struct {
	Username, Text, Outcome string
	At                      time.Time
	RunID                   int64
	State                   string
	Steps                   []stepView
	Place                   int64
	Wait                    string
	CanReplay               bool
}

type ledgerView struct {
	WorkflowID int64
	Contact    int64 // the Test run screen's commenter; 0 for the whole ledger
	ContactTxt string
	Rows       []ledgerRow
	// ResetRunID is the run the Reset test commenter button acts on.
	ResetRunID int64
}

func stepText(st LedgerStep) string {
	switch st.State {
	case "failed":
		return "failed: " + st.ErrorText
	case "sent":
		return "sent"
	}
	if st.ErrorText != "" {
		return st.ErrorText // skipped (pace), delivery uncertain
	}
	return st.State
}

func stepViews(steps []LedgerStep) []stepView {
	out := make([]stepView, len(steps))
	for i, st := range steps {
		name := stepWords[st.Step]
		if name == "" {
			name = st.Step
		}
		if st.Attempt > 1 {
			name += " (try " + strconv.Itoa(st.Attempt) + ")"
		}
		out[i] = stepView{name, stepText(st)}
	}
	return out
}

// waitWords is an estimated wait in rough plain words.
func waitWords(sec int64) string {
	d := time.Duration(sec) * time.Second
	switch {
	case d < time.Minute:
		return "under a minute"
	case d < time.Hour:
		return fmt.Sprintf("about %d minutes", int((d+30*time.Second)/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("about %.1f hours", d.Hours())
	}
	return fmt.Sprintf("about %d days", int(d.Hours()/24))
}

func (s *server) buildLedger(ctx context.Context, ws, wf int64, contact *int64) (ledgerView, error) {
	runs, err := s.svc.Runs(ctx, ws, RunFilter{Workflow: &wf, Contact: contact})
	if err != nil {
		return ledgerView{}, err
	}
	comments, err := s.svc.Comments(ctx, ws, &wf)
	if err != nil {
		return ledgerView{}, err
	}
	replayable, err := s.svc.ReplayableRuns(ctx, runs)
	if err != nil {
		return ledgerView{}, err
	}
	byRun := map[int64]LedgerRun{}
	for _, r := range runs {
		byRun[r.RunID] = r
	}
	v := ledgerView{WorkflowID: wf}
	used := map[int64]bool{}
	fill := func(row *ledgerRow, r LedgerRun) {
		row.RunID, row.State, row.Steps, row.CanReplay = r.RunID, r.State, stepViews(r.Steps), replayable[r.RunID]
		if r.Place != nil {
			row.Place = *r.Place
		}
		if r.EstimatedWaitS != nil {
			row.Wait = waitWords(*r.EstimatedWaitS)
		}
	}
	for _, c := range comments {
		if contact != nil && (c.Contact == nil || c.Contact.ID != *contact) {
			continue
		}
		row := ledgerRow{Text: c.Text, At: c.CommentedAt}
		if c.Contact != nil {
			row.Username = c.Contact.Username
		}
		if c.Outcome != nil {
			row.Outcome = *c.Outcome
		} else {
			row.Outcome = "not routed yet"
		}
		if r, ok := byRun[derefID(c.RunID)]; ok {
			fill(&row, r)
			used[r.RunID] = true
		}
		v.Rows = append(v.Rows, row)
	}
	for _, r := range runs { // runs with no comment row: started from a DM
		if used[r.RunID] {
			continue
		}
		row := ledgerRow{Username: r.Contact.Username, Outcome: "started from a DM"}
		fill(&row, r)
		v.Rows = append(v.Rows, row)
	}
	if contact != nil {
		v.Contact = *contact
		if len(runs) > 0 {
			v.ResetRunID, v.ContactTxt = runs[0].RunID, runs[0].Contact.Username
		}
	}
	return v, nil
}

func derefID(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

func (s *server) showLedger(w http.ResponseWriter, r *http.Request, sess Session, wf int64, contact *int64, status int, notice string) {
	v, err := s.buildLedger(r.Context(), sess.WorkspaceID, wf, contact)
	if err != nil {
		s.failure(w, sess, "ledger", err)
		return
	}
	title := "Ledger"
	if contact != nil {
		title = "Test run"
	}
	s.render(w, status, "ledger", pageData{Title: title, CSRF: sess.CSRF, SignedIn: true, Error: notice, Data: v})
}

func (s *server) ledgerPage(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	wf, ok := pageID(r)
	if !ok {
		s.notFound(w, sess)
		return
	}
	contact, ok := contactParam(r.URL.Query().Get("contact"))
	if !ok {
		s.notFound(w, sess)
		return
	}
	s.showLedger(w, r, sess, wf, contact, http.StatusOK, "")
}

// contactParam reads ?contact=; ok is false for a value that is not an id.
func contactParam(raw string) (*int64, bool) {
	if raw == "" {
		return nil, true
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return nil, false
	}
	return &id, true
}

func ledgerURL(wf int64, contact *int64) string {
	u := "/workflows/" + strconv.FormatInt(wf, 10) + "/ledger"
	if contact != nil {
		u += "?contact=" + strconv.FormatInt(*contact, 10)
	}
	return u
}

// runAction runs op on the run and goes back to its ledger (with the
// Test run filter when the form carries one, always for Reset); a refusal shows on that page
// in plain words with status 409.
func (s *server) runAction(alwaysFilter bool, op func(context.Context, int64, int64) error, refusal func(error) string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, _ := FromContext(r.Context())
		id, ok := pageID(r)
		if !ok {
			s.notFound(w, sess)
			return
		}
		wf, contact, err := s.svc.runInWorkspace(r.Context(), sess.WorkspaceID, id)
		if err != nil {
			s.failure(w, sess, "run action", err)
			return
		}
		var filter *int64
		if alwaysFilter || r.PostFormValue("test_run") != "" {
			filter = &contact
		}
		switch err := op(r.Context(), sess.WorkspaceID, id); {
		case err == nil:
			http.Redirect(w, r, ledgerURL(wf, filter), http.StatusSeeOther)
		case refusal(err) != "":
			s.showLedger(w, r, sess, wf, filter, http.StatusConflict, refusal(err))
		default:
			s.failure(w, sess, "run action", err)
		}
	}
}

func (s *server) replayPage(w http.ResponseWriter, r *http.Request) {
	s.runAction(false, func(ctx context.Context, ws, id int64) error {
		_, err := s.svc.ReplayRun(ctx, ws, id)
		return err
	}, func(err error) string {
		if errors.Is(err, engine.ErrNotReplayable) {
			return err.Error()
		}
		return ""
	})(w, r)
}

func (s *server) resetPage(w http.ResponseWriter, r *http.Request) {
	s.runAction(true, s.svc.ResetRun, func(err error) string {
		if errors.Is(err, engine.ErrCallInProgress) {
			return resetBusyText
		}
		return ""
	})(w, r)
}

// ---- queues ----

type queueView struct {
	Queue
	Wait        string
	FallbackKW  string // the DM keyword shown in the fallback text
	NoDMKeyword bool
}

func (s *server) queuesPage(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	queues, err := s.svc.Queues(r.Context(), sess.WorkspaceID)
	if err != nil {
		s.failure(w, sess, "queues", err)
		return
	}
	kws, err := s.svc.DMKeywords(r.Context(), sess.WorkspaceID)
	if err != nil {
		s.failure(w, sess, "queues", err)
		return
	}
	views := make([]queueView, len(queues))
	for i, q := range queues {
		v := queueView{Queue: q, Wait: waitWords(q.EstimatedWaitS)}
		if q.DMFallbackSuggested {
			if kw := kws[q.AccountID]; kw != "" {
				v.FallbackKW = strings.ToUpper(kw)
			} else {
				v.FallbackKW, v.NoDMKeyword = "LINK", true
			}
		}
		views[i] = v
	}
	s.render(w, http.StatusOK, "queues", pageData{Title: "Queue", CSRF: sess.CSRF, SignedIn: true, Data: views})
}

// ---- settings ----

type settingsAccount struct {
	AccountInfo
	Ceiling, Rate float64
	// CanLinkPage shows the Facebook Page controls (the Pages client is set).
	CanLinkPage bool
}

func (s *server) showSettings(w http.ResponseWriter, r *http.Request, sess Session, status int, notice string) {
	accounts, err := s.svc.ListAccounts(r.Context(), sess.WorkspaceID)
	if err != nil {
		s.failure(w, sess, "settings", err)
		return
	}
	queues, err := s.svc.Queues(r.Context(), sess.WorkspaceID)
	if err != nil {
		s.failure(w, sess, "settings", err)
		return
	}
	by := map[int64]Queue{}
	for _, q := range queues {
		by[q.AccountID] = q
	}
	views := make([]settingsAccount, len(accounts))
	for i, a := range accounts {
		views[i] = settingsAccount{AccountInfo: a, Ceiling: by[a.ID].CeilingPerHour, Rate: by[a.ID].GreetingRatePerHour,
			CanLinkPage: s.d.Pages != nil}
	}
	s.render(w, status, "settings", pageData{Title: "Settings", CSRF: sess.CSRF, SignedIn: true, Error: notice, Data: views, Facebook: s.d.Pages != nil})
}

func (s *server) settingsPage(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	s.showSettings(w, r, sess, http.StatusOK, "")
}

func (s *server) saveCeiling(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	id, ok := pageID(r)
	if !ok {
		s.notFound(w, sess)
		return
	}
	n, perr := strconv.Atoi(strings.TrimSpace(r.PostFormValue(ceilingFormat)))
	if perr != nil {
		n = -1 // not a number: refused like any out-of-range value
	}
	err := s.svc.SetGreetingCeiling(r.Context(), sess.WorkspaceID, id, n)
	switch {
	case err == nil:
		http.Redirect(w, r, "/settings", http.StatusSeeOther)
	case userMessage(err) != "":
		s.showSettings(w, r, sess, statusOf(err), userMessage(err))
	default:
		s.failure(w, sess, "save ceiling", err)
	}
}

func (s *server) disconnectPage(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	id, ok := pageID(r)
	if !ok {
		s.notFound(w, sess)
		return
	}
	if err := s.svc.Disconnect(r.Context(), sess.WorkspaceID, id); err != nil {
		s.failure(w, sess, "disconnect", err)
		return
	}
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}
