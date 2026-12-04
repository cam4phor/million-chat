package web_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/engine"
	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/web"
)

const (
	pubReply   = `{"kind":"public_reply","config":{"text":"Check your DMs"}}`
	greetStep  = `{"kind":"greeting","config":{"text":"Hi!","button_title":"Send it"}}`
	followStep = `{"kind":"follow_gate","config":{"ask_text":"Follow me first","done_title":"Done"}}`
	linkStep   = `{"kind":"link","config":{"text":"Here you go","url":"https://shop.example/link"}}`
)

func steps(s ...string) string { return "[" + strings.Join(s, ",") + "]" }

// aenv is a signed-in API client over the connect env.
type aenv struct {
	*cenv
	sess *http.Cookie
	csrf string
	acct int64
}

func newAPIEnv(t *testing.T) *aenv {
	t.Helper()
	c := newConnectEnv(t)
	acct, err := c.svc.Connect(context.Background(), c.ws, c.grant(), c.profile())
	if err != nil {
		t.Fatal(err)
	}
	sess, csrf := c.signIn(t)
	return &aenv{cenv: c, sess: sess, csrf: csrf, acct: acct}
}

func (a *aenv) call(method, path, body string) *httptest.ResponseRecorder {
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, path, nil)
	} else {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	}
	r.AddCookie(a.sess)
	r.Header.Set("X-CSRF-Token", a.csrf)
	return a.do(r)
}

func decodeBody[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("body %q is not the expected JSON: %v", rec.Body, err)
	}
	return v
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// create makes a draft workflow on the reel through the API.
func (a *aenv) create(t *testing.T, media string) int64 {
	t.Helper()
	rec := a.call("POST", "/api/workflows", `{"account_id":`+itoa(a.acct)+`,"media_id":"`+media+`"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	return decodeBody[struct{ ID int64 }](t, rec).ID
}

// setDraft writes the draft columns directly, so validation cases can hold
// values PUT would reject.
func (a *aenv) setDraft(t *testing.T, id int64, draftSteps string, keywords []string, dmKeyword string) {
	t.Helper()
	if keywords == nil {
		keywords = []string{}
	}
	a.exec(t, `UPDATE workflows SET draft_steps = $2::jsonb, keywords = $3, dm_keyword = $4 WHERE id = $1`, id, draftSteps, keywords, dmKeyword)
}

func (a *aenv) status(t *testing.T, id int64) string {
	t.Helper()
	var s string
	if err := a.pool.QueryRow(context.Background(), `SELECT status FROM workflows WHERE id = $1`, id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestBcryptCost_ProductionDefault(t *testing.T) {
	if prodBcryptCost != 12 || web.ProductionBcryptCost != 12 {
		t.Errorf("production bcrypt cost = %d / %d, want 12", prodBcryptCost, web.ProductionBcryptCost)
	}
}

func TestAccounts_List(t *testing.T) {
	a := newAPIEnv(t)
	rec := a.call("GET", "/api/accounts", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	type acct struct {
		ID               int64      `json:"id"`
		Username         string     `json:"username"`
		PictureURL       string     `json:"picture_url"`
		Status           string     `json:"status"`
		TokenExpiresAt   *time.Time `json:"token_expires_at"`
		LastSubscribedOK *time.Time `json:"last_subscribed_ok"`
	}
	got := decodeBody[[]acct](t, rec)
	if len(got) != 1 || got[0].ID != a.acct || got[0].Username != igProfile || got[0].PictureURL != "https://img.test/p.jpg" ||
		got[0].Status != "active" || got[0].TokenExpiresAt == nil || !got[0].TokenExpiresAt.Equal(t0.Add(60*24*time.Hour)) ||
		got[0].LastSubscribedOK == nil {
		t.Fatalf("accounts = %+v", got)
	}
	// Another workspace's account is not listed.
	other := a.otherWorkspace(t)
	a.exec(t, `INSERT INTO ig_accounts (workspace_id, ig_user_id) VALUES ($1, 'other-ig')`, other)
	if got := decodeBody[[]acct](t, a.call("GET", "/api/accounts", "")); len(got) != 1 {
		t.Errorf("accounts = %+v, want only this workspace's", got)
	}
}

func TestReels_Grid(t *testing.T) {
	a := newAPIEnv(t)
	ts := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	a.fake.SetReelPages(a.acct,
		metafake.ReelPage{Reels: []meta.Reel{
			{ID: "m1", Caption: "first", MediaType: "VIDEO", ThumbnailURL: "https://img.test/1.jpg", Permalink: "https://ig.test/r/1", Timestamp: ts},
			{ID: "m2", Caption: "second", MediaType: "VIDEO", Timestamp: ts},
		}},
		metafake.ReelPage{Reels: []meta.Reel{{ID: "m3", Timestamp: ts}}},
	)
	wf := a.create(t, "m2")

	rec := a.call("GET", "/api/accounts/"+itoa(a.acct)+"/reels", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("reels = %d %s", rec.Code, rec.Body)
	}
	type grid struct {
		Reels []struct {
			ID           string    `json:"id"`
			Caption      string    `json:"caption"`
			MediaType    string    `json:"media_type"`
			ThumbnailURL string    `json:"thumbnail_url"`
			Permalink    string    `json:"permalink"`
			Timestamp    time.Time `json:"timestamp"`
		} `json:"reels"`
		Next      string           `json:"next"`
		Workflows map[string]int64 `json:"workflows"`
	}
	g := decodeBody[grid](t, rec)
	if len(g.Reels) != 2 || g.Reels[0].ID != "m1" || g.Reels[0].Caption != "first" || g.Reels[0].ThumbnailURL != "https://img.test/1.jpg" ||
		g.Reels[0].Permalink != "https://ig.test/r/1" || g.Reels[0].MediaType != "VIDEO" || !g.Reels[0].Timestamp.Equal(ts) {
		t.Fatalf("reels = %+v", g.Reels)
	}
	if g.Next != "p1" {
		t.Errorf("next = %q, want p1", g.Next)
	}
	if !reflect.DeepEqual(g.Workflows, map[string]int64{"m2": wf}) {
		t.Errorf("workflows = %v, want m2 -> %d", g.Workflows, wf)
	}

	// The second page, by cursor; the last page has an empty next and an
	// empty (not null) workflows map.
	rec = a.call("GET", "/api/accounts/"+itoa(a.acct)+"/reels?after=p1", "")
	g = decodeBody[grid](t, rec)
	if len(g.Reels) != 1 || g.Reels[0].ID != "m3" || g.Next != "" {
		t.Errorf("page 2 = %+v", g)
	}
	if !strings.Contains(rec.Body.String(), `"workflows":{}`) {
		t.Errorf("page 2 body %s lacks an empty workflows object", rec.Body)
	}
	var afters []string
	for _, c := range a.fake.Calls() {
		if c.Kind == metafake.KindListReels {
			afters = append(afters, c.After)
		}
	}
	if !reflect.DeepEqual(afters, []string{"", "p1"}) {
		t.Errorf("ListReels cursors = %q", afters)
	}
}

func TestReels_OtherWorkspaceAndMetaError(t *testing.T) {
	a := newAPIEnv(t)
	other := a.otherWorkspace(t)
	var theirs int64
	if err := a.pool.QueryRow(context.Background(), `INSERT INTO ig_accounts (workspace_id, ig_user_id) VALUES ($1, 'other-ig') RETURNING id`, other).Scan(&theirs); err != nil {
		t.Fatal(err)
	}
	if rec := a.call("GET", "/api/accounts/"+itoa(theirs)+"/reels", ""); rec.Code != http.StatusNotFound || rec.Body.String() != "{\"error\":\"not found\"}\n" {
		t.Errorf("other workspace = %d %s", rec.Code, rec.Body)
	}
	a.fake.Script(metafake.KindListReels, "", context.DeadlineExceeded)
	rec := a.call("GET", "/api/accounts/"+itoa(a.acct)+"/reels", "")
	if rec.Code != http.StatusBadGateway {
		t.Errorf("meta error = %d %s, want 502", rec.Code, rec.Body)
	}
	if e := decodeBody[map[string]string](t, rec)["error"]; e == "" {
		t.Errorf("no error text: %s", rec.Body)
	}
}

func TestWorkflow_CreateIsDraft(t *testing.T) {
	a := newAPIEnv(t)
	id := a.create(t, "m1")
	var status string
	var published *time.Time
	var draft, live string
	if err := a.pool.QueryRow(context.Background(), `SELECT status, published_at, draft_steps::text, live_steps::text FROM workflows WHERE id = $1`, id).
		Scan(&status, &published, &draft, &live); err != nil {
		t.Fatal(err)
	}
	if status != "draft" || published != nil || draft != "[]" || live != "[]" {
		t.Errorf("status %q published %v draft %s live %s", status, published, draft, live)
	}
	for _, body := range []string{`{"account_id":` + itoa(a.acct) + `,"media_id":"  "}`, `{"account_id":` + itoa(a.acct) + `}`, `not json`} {
		if rec := a.call("POST", "/api/workflows", body); rec.Code != http.StatusBadRequest {
			t.Errorf("body %q = %d, want 400", body, rec.Code)
		}
	}
}

func TestWorkflow_OneReelOneWorkflow(t *testing.T) {
	a := newAPIEnv(t)
	a.create(t, "m1")
	rec := a.call("POST", "/api/workflows", `{"account_id":`+itoa(a.acct)+`,"media_id":"m1"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("second POST = %d %s, want 409", rec.Code, rec.Body)
	}
	if e := decodeBody[map[string]string](t, rec)["error"]; e == "" {
		t.Errorf("no error text: %s", rec.Body)
	}
	if n := a.count(t, `SELECT count(*) FROM workflows`); n != 1 {
		t.Errorf("workflows = %d, want 1", n)
	}
}

func TestWorkflow_UpdateAndGet(t *testing.T) {
	a := newAPIEnv(t)
	id := a.create(t, "m1")
	body := `{"draft_steps":` + steps(greetStep, linkStep) + `,"keywords":["  LINK ","price"],"dm_keyword":" link "}`
	if rec := a.call("PUT", "/api/workflows/"+itoa(id), body); rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d %s", rec.Code, rec.Body)
	}
	rec := a.call("GET", "/api/workflows/"+itoa(id), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d %s", rec.Code, rec.Body)
	}
	type spec struct {
		Kind   string          `json:"kind"`
		Config json.RawMessage `json:"config"`
	}
	w := decodeBody[struct {
		ID         int64      `json:"id"`
		AccountID  int64      `json:"account_id"`
		MediaID    string     `json:"media_id"`
		Status     string     `json:"status"`
		Draft      []spec     `json:"draft_steps"`
		Live       []spec     `json:"live_steps"`
		Keywords   []string   `json:"keywords"`
		DMKeyword  string     `json:"dm_keyword"`
		Published  *time.Time `json:"published_at"`
		SharedDMKW []struct {
			WorkflowID int64  `json:"workflow_id"`
			MediaID    string `json:"media_id"`
		} `json:"shared_dm_keyword"`
	}](t, rec)
	if w.ID != id || w.AccountID != a.acct || w.MediaID != "m1" || w.Status != "draft" || len(w.Draft) != 2 || w.Draft[0].Kind != "greeting" ||
		len(w.Live) != 0 || !reflect.DeepEqual(w.Keywords, []string{"LINK", "price"}) || w.DMKeyword != "link" || w.Published != nil {
		t.Errorf("workflow = %+v", w)
	}
	if !strings.Contains(rec.Body.String(), `"shared_dm_keyword":[]`) {
		t.Errorf("body %s lacks an empty shared_dm_keyword list", rec.Body)
	}

	// An empty keyword is refused and changes nothing.
	for _, bad := range []string{`"keywords":["ok","  "]`, `"keywords":[""]`} {
		rec := a.call("PUT", "/api/workflows/"+itoa(id), `{"draft_steps":[],`+bad+`,"dm_keyword":""}`)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d %s, want 400", bad, rec.Code, rec.Body)
		}
	}
	if n := a.count(t, `SELECT count(*) FROM workflows WHERE id = $1 AND keywords = ARRAY['LINK','price']`, id); n != 1 {
		t.Error("a refused PUT changed the keywords")
	}
}

func TestPublish_Valid(t *testing.T) {
	a := newAPIEnv(t)
	id := a.create(t, "m1")
	a.setDraft(t, id, steps(pubReply, greetStep, followStep), nil, "")
	a.exec(t, `UPDATE workflows SET draft_steps = $2::jsonb WHERE id = $1`, id, steps(pubReply, greetStep, linkStep))

	// A run made before the publish holds its own copy of the steps.
	a.exec(t, `UPDATE workflows SET live_steps = '[{"kind":"greeting","config":{"text":"old","button_title":"x"}}]' WHERE id = $1`, id)
	a.exec(t, `INSERT INTO contacts (ig_account_id, ig_user_id) VALUES ($1, 'c1')`, a.acct)
	a.exec(t, `INSERT INTO runs (workflow_id, ig_account_id, contact_id, origin, state, step, limit_kind, created_at, due_at, steps)
		SELECT w.id, $1, ct.id, 'comment', 'Queued', 'greeting', 'private_reply', $2, $2, w.live_steps
		FROM workflows w, contacts ct WHERE w.id = $3 AND ct.ig_account_id = $1`, a.acct, t0, id)

	rec := a.call("POST", "/api/workflows/"+itoa(id)+"/publish", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("publish = %d %s", rec.Code, rec.Body)
	}
	got := decodeBody[struct {
		PublishedAt time.Time `json:"published_at"`
	}](t, rec)
	if !got.PublishedAt.Equal(t0) {
		t.Errorf("published_at = %v, want %v", got.PublishedAt, t0)
	}
	if n := a.count(t, `SELECT count(*) FROM workflows WHERE id = $1 AND status = 'active' AND published_at = $2 AND live_steps = draft_steps AND jsonb_array_length(live_steps) = 3`, id, t0); n != 1 {
		t.Error("workflow is not active with live = draft and published_at set")
	}
	if n := a.count(t, `SELECT count(*) FROM runs WHERE workflow_id = $1 AND steps = '[{"kind":"greeting","config":{"text":"old","button_title":"x"}}]'::jsonb`, id); n != 1 {
		t.Error("the earlier run's steps changed")
	}

	// Publishing again (a changed draft) moves it live again, still active.
	a.clk.Advance(time.Hour)
	a.exec(t, `UPDATE workflows SET draft_steps = $2::jsonb WHERE id = $1`, id, steps(greetStep, linkStep))
	if rec := a.call("POST", "/api/workflows/"+itoa(id)+"/publish", ""); rec.Code != http.StatusOK {
		t.Fatalf("republish = %d %s", rec.Code, rec.Body)
	}
	if n := a.count(t, `SELECT count(*) FROM workflows WHERE id = $1 AND status = 'active' AND jsonb_array_length(live_steps) = 2 AND published_at = $2`, id, t0.Add(time.Hour)); n != 1 {
		t.Error("republish did not copy the new draft")
	}
}

func TestPublish_Paused_ResumesHeldRuns(t *testing.T) {
	a := newAPIEnv(t)
	id := a.create(t, "m1")
	a.setDraft(t, id, steps(greetStep, linkStep), nil, "")
	a.exec(t, `UPDATE workflows SET status = 'paused' WHERE id = $1`, id)
	a.exec(t, `INSERT INTO contacts (ig_account_id, ig_user_id) VALUES ($1, 'c1')`, a.acct)
	a.exec(t, `INSERT INTO runs (workflow_id, ig_account_id, contact_id, origin, state, step, limit_kind, created_at, due_at)
		SELECT $3, $1, ct.id, 'comment', 'Held', 'greeting', 'private_reply', $2, $2 FROM contacts ct WHERE ct.ig_account_id = $1`, a.acct, t0, id)
	if rec := a.call("POST", "/api/workflows/"+itoa(id)+"/publish", ""); rec.Code != http.StatusOK {
		t.Fatalf("publish = %d %s", rec.Code, rec.Body)
	}
	if a.status(t, id) != "active" {
		t.Errorf("status = %s, want active", a.status(t, id))
	}
	if n := a.count(t, `SELECT count(*) FROM runs WHERE workflow_id = $1 AND state = 'Queued'`, id); n != 1 {
		t.Error("the Held run was not moved to Queued")
	}
}

func TestPublish_Invalid(t *testing.T) {
	long := strings.Repeat("a", 31)
	type problem struct {
		Step    string `json:"step"`
		Message string `json:"message"`
	}
	cases := []struct {
		name     string
		steps    string
		keywords []string
		dm       string
		want     []problem
	}{
		{"no steps", `[]`, nil, "", []problem{{"greeting", "add a greeting"}, {"link", "add a link"}}},
		{"no greeting", steps(linkStep), nil, "", []problem{{"greeting", "add a greeting"}}},
		{"no link", steps(greetStep), nil, "", []problem{{"link", "add a link"}}},
		{"five steps", steps(pubReply, greetStep, followStep, linkStep, linkStep), nil, "",
			[]problem{{"", "a workflow has at most 4 steps"}, {"link", "only one link is allowed"}}},
		{"link before greeting", steps(linkStep, greetStep), nil, "",
			[]problem{{"greeting", "greeting is out of order: steps go public reply, greeting, follow gate, link"}}},
		{"public reply after greeting", steps(greetStep, pubReply, linkStep), nil, "",
			[]problem{{"public_reply", "public reply is out of order: steps go public reply, greeting, follow gate, link"}}},
		{"follow gate after link", steps(greetStep, linkStep, followStep), nil, "",
			[]problem{{"follow_gate", "follow gate is out of order: steps go public reply, greeting, follow gate, link"}}},
		{"two greetings", steps(greetStep, greetStep, linkStep), nil, "", []problem{{"greeting", "only one greeting is allowed"}}},
		{"link not https", steps(greetStep, `{"kind":"link","config":{"text":"x","url":"http://shop.example"}}`), nil, "",
			[]problem{{"link", "link must start with https://"}}},
		{"link relative", steps(greetStep, `{"kind":"link","config":{"text":"x","url":"shop.example/a"}}`), nil, "",
			[]problem{{"link", "link must start with https://"}}},
		{"button title long", steps(`{"kind":"greeting","config":{"text":"Hi","button_title":"`+strings.Repeat("b", 21)+`"}}`, linkStep), nil, "",
			[]problem{{"greeting", "button title is at most 20 characters"}}},
		{"greeting text empty", steps(`{"kind":"greeting","config":{"text":"","button_title":"Go"}}`, linkStep), nil, "",
			[]problem{{"greeting", "greeting text is required"}}},
		{"greeting text long", steps(`{"kind":"greeting","config":{"text":"`+strings.Repeat("a", 1001)+`","button_title":"Go"}}`, linkStep), nil, "",
			[]problem{{"greeting", "greeting text is at most 1000 characters"}}},
		{"follow gate empty ask", steps(greetStep, `{"kind":"follow_gate","config":{"ask_text":"","done_title":"Done"}}`, linkStep), nil, "",
			[]problem{{"follow_gate", "follow request text is required"}}},
		{"unknown kind", steps(greetStep, `{"kind":"carrier_pigeon","config":{}}`, linkStep), nil, "",
			[]problem{{"carrier_pigeon", "unknown step type"}}},
		{"keyword with space", steps(greetStep, linkStep), []string{"two words"}, "", []problem{{"keywords", `keyword "two words" can't contain spaces`}}},
		{"keyword too long", steps(greetStep, linkStep), []string{long}, "", []problem{{"keywords", `keyword "` + long + `" is at most 30 characters`}}},
		{"keyword empty", steps(greetStep, linkStep), []string{"ok", ""}, "", []problem{{"keywords", "keywords can't be empty"}}},
		{"dm keyword two words", steps(greetStep, linkStep), nil, "send link", []problem{{"dm_keyword", "DM keyword must be a single word"}}},
		{"every error at once", steps(`{"kind":"link","config":{"text":"x","url":"ftp://a"}}`), []string{"a b"}, "x y",
			[]problem{{"greeting", "add a greeting"}, {"link", "link must start with https://"}, {"keywords", `keyword "a b" can't contain spaces`}, {"dm_keyword", "DM keyword must be a single word"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := newAPIEnv(t)
			id := a.create(t, "m1")
			a.setDraft(t, id, c.steps, c.keywords, c.dm)
			rec := a.call("POST", "/api/workflows/"+itoa(id)+"/publish", "")
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("publish = %d %s, want 422", rec.Code, rec.Body)
			}
			got := decodeBody[struct {
				Errors []problem `json:"errors"`
			}](t, rec).Errors
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("errors = %+v\nwant     %+v", got, c.want)
			}
			if a.status(t, id) != "draft" || a.count(t, `SELECT count(*) FROM workflows WHERE id = $1 AND live_steps = '[]' AND published_at IS NULL`, id) != 1 {
				t.Error("a refused publish changed the workflow")
			}
		})
	}
}

func TestPublish_ValidKeywordAndStepCombos(t *testing.T) {
	a := newAPIEnv(t)
	for i, c := range []struct {
		steps string
		kws   []string
		dm    string
	}{
		{steps(greetStep, linkStep), nil, ""},
		{steps(pubReply, greetStep, linkStep), []string{"LINK", strings.Repeat("é", 30)}, "link"},
		{steps(greetStep, followStep, linkStep), []string{"a"}, "x"},
	} {
		id := a.create(t, "m"+itoa(int64(i)))
		a.setDraft(t, id, c.steps, c.kws, c.dm)
		if rec := a.call("POST", "/api/workflows/"+itoa(id)+"/publish", ""); rec.Code != http.StatusOK {
			t.Errorf("case %d: publish = %d %s", i, rec.Code, rec.Body)
		}
	}
}

func TestSharedDMKeyword(t *testing.T) {
	a := newAPIEnv(t)
	w1, w2, w3, w4, w5 := a.create(t, "m1"), a.create(t, "m2"), a.create(t, "m3"), a.create(t, "m4"), a.create(t, "m5")
	for id, kw := range map[int64]string{w1: "LINK", w2: "link", w3: "price", w4: "Link", w5: "link"} {
		a.setDraft(t, id, `[]`, nil, kw)
	}
	a.exec(t, `UPDATE workflows SET status = 'active' WHERE id = ANY($1)`, []int64{w1, w2})
	a.exec(t, `UPDATE workflows SET status = 'paused' WHERE id = $1`, w4)
	// w5 stays a draft.
	type shared struct {
		WorkflowID int64  `json:"workflow_id"`
		MediaID    string `json:"media_id"`
	}
	get := func(id int64) []shared {
		rec := a.call("GET", "/api/workflows/"+itoa(id), "")
		return decodeBody[struct {
			S []shared `json:"shared_dm_keyword"`
		}](t, rec).S
	}
	// R59: only active and paused workflows, the ones a DM can pick.
	if got := get(w1); !reflect.DeepEqual(got, []shared{{w2, "m2"}, {w4, "m4"}}) {
		t.Errorf("w1 shares with %+v, want m2 and m4 (not the draft m5)", got)
	}
	if got := get(w2); !reflect.DeepEqual(got, []shared{{w1, "m1"}, {w4, "m4"}}) {
		t.Errorf("w2 shares with %+v, want m1 and m4", got)
	}
	if got := get(w3); len(got) != 0 {
		t.Errorf("w3 shares with %+v, want none", got)
	}
	a.exec(t, `UPDATE workflows SET status = 'unpublished' WHERE id = ANY($1)`, []int64{w2, w4})
	if got := get(w1); len(got) != 0 {
		t.Errorf("w1 shares with %+v after w2 and w4 unpublished, want none", got)
	}
}

// R57: publishing an unpublished workflow makes it active again and reopens
// the runs the unpublish expired.
func TestPublish_AfterUnpublish(t *testing.T) {
	a := newAPIEnv(t)
	id := a.create(t, "m1")
	a.setDraft(t, id, steps(greetStep, linkStep), nil, "")
	path := "/api/workflows/" + itoa(id)
	if rec := a.call("POST", path+"/publish", ""); rec.Code != http.StatusOK {
		t.Fatalf("publish = %d %s", rec.Code, rec.Body)
	}
	a.exec(t, `INSERT INTO contacts (ig_account_id, ig_user_id) VALUES ($1, 'c1'), ($1, 'c2')`, a.acct)
	a.exec(t, `INSERT INTO runs (workflow_id, ig_account_id, contact_id, origin, state, step, limit_kind, created_at, due_at, expired_by)
		SELECT $3, $1, ct.id, 'comment', CASE WHEN ct.ig_user_id = 'c1' THEN 'Queued' ELSE 'Expired' END, 'greeting', 'private_reply', $2, $2,
		       CASE WHEN ct.ig_user_id = 'c1' THEN '' ELSE 'deadline' END
		FROM contacts ct WHERE ct.ig_account_id = $1`, a.acct, t0, id)
	if rec := a.call("POST", path+"/unpublish", ""); rec.Code != http.StatusOK {
		t.Fatalf("unpublish = %d %s", rec.Code, rec.Body)
	}
	if n := a.count(t, `SELECT count(*) FROM runs WHERE workflow_id = $1 AND state = 'Expired' AND expired_by = 'unpublish'`, id); n != 1 {
		t.Fatalf("expired by unpublish = %d, want 1", n)
	}

	a.clk.Advance(time.Hour)
	a.exec(t, `UPDATE workflows SET draft_steps = $2::jsonb WHERE id = $1`, id, steps(pubReply, greetStep, linkStep))
	rec := a.call("POST", path+"/publish", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("republish = %d %s", rec.Code, rec.Body)
	}
	if n := a.count(t, `SELECT count(*) FROM workflows WHERE id = $1 AND status = 'active' AND published_at = $2 AND jsonb_array_length(live_steps) = 3`, id, t0.Add(time.Hour)); n != 1 {
		t.Error("workflow is not active with the new steps live")
	}
	if n := a.count(t, `SELECT count(*) FROM runs WHERE workflow_id = $1 AND state = 'Expired' AND expired_by = 'deadline'`, id); n != 2 {
		t.Errorf("expired by deadline = %d, want 2 (both Expired runs)", n)
	}
	if n := a.count(t, `SELECT count(*) FROM runs WHERE workflow_id = $1 AND expired_by = 'unpublish'`, id); n != 0 {
		t.Errorf("expired by unpublish = %d, want 0", n)
	}
	if n := a.count(t, `SELECT count(*) FROM runs WHERE workflow_id = $1 AND state = 'Queued'`, id); n != 0 {
		t.Errorf("queued = %d, want 0: reopening must not restart a run by itself", n)
	}
}

func TestPauseResumeUnpublish_API(t *testing.T) {
	a := newAPIEnv(t)
	id := a.create(t, "m1")
	path := "/api/workflows/" + itoa(id)

	// A draft has nothing to pause: 409, status untouched.
	for _, op := range []string{"pause", "resume", "unpublish"} {
		rec := a.call("POST", path+"/"+op, "")
		if rec.Code != http.StatusConflict || decodeBody[map[string]string](t, rec)["error"] != "publish this workflow first" {
			t.Errorf("%s on a draft = %d %s", op, rec.Code, rec.Body)
		}
	}
	if a.status(t, id) != "draft" {
		t.Fatalf("status = %s, want draft", a.status(t, id))
	}

	a.setDraft(t, id, steps(greetStep, linkStep), nil, "")
	if rec := a.call("POST", path+"/publish", ""); rec.Code != http.StatusOK {
		t.Fatalf("publish = %d %s", rec.Code, rec.Body)
	}
	a.exec(t, `INSERT INTO contacts (ig_account_id, ig_user_id) VALUES ($1, 'c1')`, a.acct)
	a.exec(t, `INSERT INTO runs (workflow_id, ig_account_id, contact_id, origin, state, step, limit_kind, created_at, due_at)
		SELECT $3, $1, ct.id, 'comment', 'Queued', 'greeting', 'private_reply', $2, $2 FROM contacts ct WHERE ct.ig_account_id = $1`, a.acct, t0, id)
	runState := func() string {
		var s string
		if err := a.pool.QueryRow(context.Background(), `SELECT state FROM runs WHERE workflow_id = $1`, id).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}

	step := func(op, wantStatus, wantRun string) {
		t.Helper()
		rec := a.call("POST", path+"/"+op, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", op, rec.Code, rec.Body)
		}
		if got := decodeBody[map[string]string](t, rec)["status"]; got != wantStatus {
			t.Errorf("%s answered status %q, want %q", op, got, wantStatus)
		}
		if a.status(t, id) != wantStatus || runState() != wantRun {
			t.Errorf("after %s: workflow %s, run %s; want %s, %s", op, a.status(t, id), runState(), wantStatus, wantRun)
		}
	}
	step("pause", "paused", "Held")
	step("resume", "active", "Queued")
	step("unpublish", "unpublished", "Expired")

	// The engine functions are what ran: the same call by hand is a no-op now.
	if err := engine.Pause(context.Background(), a.pool, a.clk, id); err != nil || a.status(t, id) != "unpublished" {
		t.Errorf("engine.Pause after unpublish: %v, status %s", err, a.status(t, id))
	}
}

func TestWorkflowAPI_OtherWorkspace404(t *testing.T) {
	a := newAPIEnv(t)
	other := a.otherWorkspace(t)
	var theirAcct, theirWf int64
	ctx := context.Background()
	if err := a.pool.QueryRow(ctx, `INSERT INTO ig_accounts (workspace_id, ig_user_id) VALUES ($1, 'other-ig') RETURNING id`, other).Scan(&theirAcct); err != nil {
		t.Fatal(err)
	}
	if err := a.pool.QueryRow(ctx, `INSERT INTO workflows (ig_account_id, media_id, status) VALUES ($1, 'theirs', 'active') RETURNING id`, theirAcct).Scan(&theirWf); err != nil {
		t.Fatal(err)
	}
	p := "/api/workflows/" + itoa(theirWf)
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/api/workflows", `{"account_id":` + itoa(theirAcct) + `,"media_id":"m9"}`},
		{"GET", p, ""},
		{"PUT", p, `{"draft_steps":[],"keywords":[],"dm_keyword":""}`},
		{"POST", p + "/publish", ""},
		{"POST", p + "/pause", ""},
		{"POST", p + "/resume", ""},
		{"POST", p + "/unpublish", ""},
		{"GET", "/api/workflows/999999", ""},
	} {
		rec := a.call(c.method, c.path, c.body)
		if rec.Code != http.StatusNotFound || rec.Body.String() != "{\"error\":\"not found\"}\n" {
			t.Errorf("%s %s = %d %s, want 404 not found", c.method, c.path, rec.Code, rec.Body)
		}
	}
	if a.status(t, theirWf) != "active" || a.count(t, `SELECT count(*) FROM workflows WHERE ig_account_id = $1`, theirAcct) != 1 {
		t.Error("another workspace's data changed")
	}
}

func TestWorkflowAPI_SessionAndCSRF(t *testing.T) {
	a := newAPIEnv(t)
	id := a.create(t, "m1")
	for _, c := range []struct{ method, path string }{
		{"POST", "/api/workflows"},
		{"PUT", "/api/workflows/" + itoa(id)},
		{"POST", "/api/workflows/" + itoa(id) + "/publish"},
		{"POST", "/api/workflows/" + itoa(id) + "/pause"},
		{"POST", "/api/workflows/" + itoa(id) + "/resume"},
		{"POST", "/api/workflows/" + itoa(id) + "/unpublish"},
	} {
		r := httptest.NewRequest(c.method, c.path, strings.NewReader(`{}`))
		r.AddCookie(a.sess)
		if rec := a.do(r); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s without CSRF = %d, want 403", c.method, c.path, rec.Code)
		}
		if rec := a.do(httptest.NewRequest(c.method, c.path, strings.NewReader(`{}`))); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without a session = %d, want 401", c.method, c.path, rec.Code)
		}
	}
	for _, p := range []string{"/api/accounts", "/api/accounts/1/reels", "/api/workflows/" + itoa(id)} {
		if rec := a.do(httptest.NewRequest("GET", p, nil)); rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s without a session = %d, want 401", p, rec.Code)
		}
	}
}
