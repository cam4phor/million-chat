package web_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/meta/metafake"
)

// get fetches a page as the signed-in user.
func (a *aenv) get(path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.AddCookie(a.sess)
	return a.do(r)
}

// postForm submits a form with the csrf field set.
func (a *aenv) postForm(path string, v url.Values) *httptest.ResponseRecorder {
	if v == nil {
		v = url.Values{}
	}
	v.Set("csrf", a.csrf)
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(v.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(a.sess)
	return a.do(r)
}

func (a *aenv) wfPath(id int64, tail string) string { return "/workflows/" + itoa(id) + tail }

func (a *aenv) draftOf(t *testing.T, id int64) (draft, live string) {
	t.Helper()
	if err := a.pool.QueryRow(context.Background(), `SELECT draft_steps::text, live_steps::text FROM workflows WHERE id = $1`, id).Scan(&draft, &live); err != nil {
		t.Fatal(err)
	}
	return
}

func normJSON(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("%q: %v", s, err)
	}
	return v
}

func TestHome_AccountsOrConnect(t *testing.T) {
	a := newAPIEnv(t)
	body := a.get("/").Body.String()
	if !strings.Contains(body, "/accounts/"+itoa(a.acct)+"/reels") || !strings.Contains(body, igProfile) {
		t.Errorf("home lacks the account link: %s", body)
	}
	a.exec(t, `DELETE FROM rate_buckets`)
	a.exec(t, `DELETE FROM ig_accounts`)
	body = a.get("/").Body.String()
	if !strings.Contains(body, "Connect with Instagram") || !strings.Contains(body, "/auth/instagram/start") {
		t.Errorf("empty home lacks the Connect button: %s", body)
	}
}

func TestReelsPage(t *testing.T) {
	a := newAPIEnv(t)
	ts := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	long := strings.Repeat("abcdefghij", 8) // 80 chars
	a.fake.SetReelPages(a.acct, metafake.ReelPage{Reels: []meta.Reel{
		{ID: "1789000000001", Caption: long, MediaType: "VIDEO", ThumbnailURL: "https://img.test/1.jpg", Timestamp: ts},
		{ID: "1789000000002", Caption: "second reel", MediaType: "VIDEO", Timestamp: ts},
		{ID: "1789000000003", Caption: "third reel", MediaType: "VIDEO", Timestamp: ts},
	}})
	wf := a.create(t, "1789000000002")

	rec := a.get("/accounts/" + itoa(a.acct) + "/reels")
	if rec.Code != http.StatusOK {
		t.Fatalf("reels = %d %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	if n := strings.Count(body, `class="reel-card"`); n != 3 {
		t.Errorf("%d cards, want 3", n)
	}
	for _, want := range []string{long[:60], "000001", "000002", "000003", "second reel", "1 Dec 2026", "https://img.test/1.jpg",
		`status-draft`, "/workflows/" + itoa(wf) + "/edit", "Set up"} {
		if !strings.Contains(body, want) {
			t.Errorf("reels page lacks %q", want)
		}
	}
	if strings.Contains(body, long[:61]) {
		t.Errorf("caption not cut at 60 characters")
	}
	// The unworked reels' Set up form posts media_id with the CSRF field.
	if !strings.Contains(body, `name="media_id" value="1789000000001"`) || !strings.Contains(body, `name="csrf" value="`+a.csrf+`"`) {
		t.Errorf("Set up form lacks media_id or csrf")
	}

	// Set up creates a draft and redirects to its editor.
	rec = a.postForm("/accounts/"+itoa(a.acct)+"/workflows", url.Values{"media_id": {"1789000000003"}})
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/workflows/") ||
		!strings.HasSuffix(rec.Header().Get("Location"), "/edit") {
		t.Fatalf("set up = %d -> %q", rec.Code, rec.Header().Get("Location"))
	}
	if n := a.count(t, `SELECT count(*) FROM workflows WHERE media_id = '1789000000003' AND status = 'draft'`); n != 1 {
		t.Errorf("workflow rows = %d", n)
	}
}

func TestEditor_SaveDraft(t *testing.T) {
	a := newAPIEnv(t)
	wf := a.create(t, "m1")
	live := steps(pubReply)
	a.exec(t, `UPDATE workflows SET live_steps = $2::jsonb WHERE id = $1`, wf, live)
	_, liveBefore := a.draftOf(t, wf)

	form := url.Values{
		"keywords": {"LINK, guide"}, "dm_keyword": {"link"},
		"step1_kind": {"public_reply"}, "step1_text": {"Check your DMs"},
		"step2_kind": {"greeting"}, "step2_text": {"Hi!"}, "step2_button_title": {"Send it"},
		"step3_kind": {"link"}, "step3_text": {"Here you go"}, "step3_url": {"https://shop.example/link"},
	}
	rec := a.postForm(a.wfPath(wf, "/edit"), form)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != a.wfPath(wf, "/edit") {
		t.Fatalf("save = %d -> %q %s", rec.Code, rec.Header().Get("Location"), rec.Body)
	}
	draft, liveAfter := a.draftOf(t, wf)
	if !reflect.DeepEqual(normJSON(t, draft), normJSON(t, steps(pubReply, greetStep, linkStep))) {
		t.Errorf("draft_steps = %s", draft)
	}
	if liveAfter != liveBefore {
		t.Errorf("live changed: %s -> %s", liveBefore, liveAfter)
	}
	w, err := a.svc.GetWorkflow(context.Background(), a.ws, wf)
	if err != nil || !reflect.DeepEqual(w.Keywords, []string{"LINK", "guide"}) || w.DMKeyword != "link" {
		t.Errorf("keywords %q dm %q err %v", w.Keywords, w.DMKeyword, err)
	}

	// The editor shows what was saved, including the status.
	body := a.get(a.wfPath(wf, "/edit")).Body.String()
	for _, want := range []string{"LINK, guide", `value="link"`, "Check your DMs", "Send it", "https://shop.example/link", "status-draft"} {
		if !strings.Contains(body, want) {
			t.Errorf("editor lacks %q", want)
		}
	}

	// Empty keywords mean any comment; a kind of none leaves a slot out.
	form = url.Values{"keywords": {""}, "step1_kind": {"link"}, "step1_text": {"x"}, "step1_url": {"https://a.example"}, "step2_kind": {""}}
	if rec := a.postForm(a.wfPath(wf, "/edit"), form); rec.Code != http.StatusSeeOther {
		t.Fatalf("save = %d %s", rec.Code, rec.Body)
	}
	w, _ = a.svc.GetWorkflow(context.Background(), a.ws, wf)
	if len(w.Keywords) != 0 || len(w.DraftSteps) != 1 {
		t.Errorf("keywords %q steps %v", w.Keywords, w.DraftSteps)
	}
}

func TestEditor_SharedDMKeyword(t *testing.T) {
	a := newAPIEnv(t)
	other := a.create(t, "m-other")
	a.setDraft(t, other, steps(greetStep, linkStep), nil, "guide")
	a.exec(t, `UPDATE workflows SET status = 'active' WHERE id = $1`, other)
	wf := a.create(t, "m-this")
	a.setDraft(t, wf, "[]", nil, "GUIDE")
	body := a.get(a.wfPath(wf, "/edit")).Body.String()
	if !strings.Contains(body, "Also used by") || !strings.Contains(body, "m-other") {
		t.Errorf("editor lacks the shared DM keyword note")
	}
}

func TestReview_ShowsErrors(t *testing.T) {
	a := newAPIEnv(t)
	wf := a.create(t, "m1")
	a.setDraft(t, wf, steps(pubReply, greetStep), []string{"hi"}, "")
	body := a.get(a.wfPath(wf, "/review")).Body.String()
	if !strings.Contains(body, "add a link") {
		t.Errorf("review lacks 'add a link': %s", body)
	}
	if !strings.Contains(body, `id="publish"`) || !regexpDisabled(body) {
		t.Errorf("Publish is not disabled: %s", body)
	}
	// Posting anyway re-validates and shows the errors; nothing goes live.
	rec := a.postForm(a.wfPath(wf, "/publish"), nil)
	if !strings.Contains(rec.Body.String(), "add a link") || a.status(t, wf) != "draft" {
		t.Errorf("publish of an invalid draft: %d status %s", rec.Code, a.status(t, wf))
	}
	if rec.Code == http.StatusConflict {
		t.Errorf("raw 409")
	}
}

func regexpDisabled(body string) bool {
	i := strings.Index(body, `id="publish"`)
	if i < 0 {
		return false
	}
	start := strings.LastIndex(body[:i], "<button")
	end := strings.Index(body[i:], ">")
	return start >= 0 && strings.Contains(body[start:i+end], "disabled")
}

func TestPublishFlow(t *testing.T) {
	a := newAPIEnv(t)
	wf := a.create(t, "m1")
	a.setDraft(t, wf, steps(pubReply, greetStep, linkStep), []string{"hi"}, "")
	body := a.get(a.wfPath(wf, "/review")).Body.String()
	if regexpDisabled(body) {
		t.Errorf("Publish disabled for a valid draft")
	}
	rec := a.postForm(a.wfPath(wf, "/publish"), nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("publish = %d %s", rec.Code, rec.Body)
	}
	if got := a.status(t, wf); got != "active" {
		t.Fatalf("status = %s", got)
	}
	if body := a.get(a.wfPath(wf, "/edit")).Body.String(); !strings.Contains(body, "status-active") {
		t.Errorf("editor does not show active")
	}
	for _, step := range []struct{ op, want string }{{"pause", "paused"}, {"resume", "active"}, {"unpublish", "unpublished"}} {
		if rec := a.postForm(a.wfPath(wf, "/"+step.op), nil); rec.Code != http.StatusSeeOther {
			t.Fatalf("%s = %d %s", step.op, rec.Code, rec.Body)
		}
		if got := a.status(t, wf); got != step.want {
			t.Errorf("after %s status = %s, want %s", step.op, got, step.want)
		}
	}
}

func TestPages_ServiceErrorsShownOnPage(t *testing.T) {
	a := newAPIEnv(t)
	wf := a.create(t, "m1")
	rec := a.postForm(a.wfPath(wf, "/pause"), nil)
	if !strings.Contains(rec.Body.String(), "publish this workflow first") || !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
		t.Errorf("pause on draft = %d %s", rec.Code, rec.Body)
	}
	// Buttons appear only where allowed: a draft offers none of the three.
	body := a.get(a.wfPath(wf, "/review")).Body.String()
	for _, op := range []string{"/pause", "/resume", "/unpublish"} {
		if strings.Contains(body, a.wfPath(wf, op)) {
			t.Errorf("draft offers %s", op)
		}
	}
}

func TestPages_OtherWorkspace404(t *testing.T) {
	a := newAPIEnv(t)
	other := a.otherWorkspace(t)
	var acctB, wfB int64
	if err := a.pool.QueryRow(context.Background(), `INSERT INTO ig_accounts (workspace_id, ig_user_id) VALUES ($1, 'b-ig') RETURNING id`, other).Scan(&acctB); err != nil {
		t.Fatal(err)
	}
	if err := a.pool.QueryRow(context.Background(), `INSERT INTO workflows (ig_account_id, media_id, status) VALUES ($1, 'bm', 'draft') RETURNING id`, acctB).Scan(&wfB); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ method, path string }{
		{"GET", "/accounts/" + itoa(acctB) + "/reels"},
		{"POST", "/accounts/" + itoa(acctB) + "/workflows"},
		{"GET", a.wfPath(wfB, "/edit")}, {"POST", a.wfPath(wfB, "/edit")},
		{"GET", a.wfPath(wfB, "/review")}, {"POST", a.wfPath(wfB, "/publish")},
		{"POST", a.wfPath(wfB, "/pause")}, {"POST", a.wfPath(wfB, "/resume")}, {"POST", a.wfPath(wfB, "/unpublish")},
		{"GET", "/workflows/abc/edit"},
	} {
		var rec *httptest.ResponseRecorder
		if c.method == "GET" {
			rec = a.get(c.path)
		} else {
			rec = a.postForm(c.path, url.Values{"media_id": {"x"}})
		}
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
			t.Errorf("%s %s = %d %s", c.method, c.path, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
	if a.status(t, wfB) != "draft" {
		t.Errorf("other workspace's workflow changed")
	}
}

func TestPages_NeedSessionAndCSRF(t *testing.T) {
	a := newAPIEnv(t)
	wf := a.create(t, "m1")
	r := httptest.NewRequest("GET", a.wfPath(wf, "/edit"), nil)
	if rec := a.do(r); rec.Code != http.StatusSeeOther {
		t.Errorf("signed out = %d", rec.Code)
	}
	r = httptest.NewRequest("POST", a.wfPath(wf, "/publish"), nil)
	r.AddCookie(a.sess)
	if rec := a.do(r); rec.Code != http.StatusForbidden {
		t.Errorf("no csrf = %d", rec.Code)
	}
}

func TestTemplates_EscapeUserText(t *testing.T) {
	a := newAPIEnv(t)
	evil := "<script>x</script>"
	a.fake.SetReelPages(a.acct, metafake.ReelPage{Reels: []meta.Reel{{ID: "m1", Caption: evil, MediaType: "VIDEO", Timestamp: t0}}})
	wf := a.create(t, "m1")
	a.setDraft(t, wf, `[{"kind":"greeting","config":{"text":"`+`<script>x</script>`+`","button_title":"<b>"}},{"kind":"link","config":{"text":"t","url":"https://a.example"}}]`,
		[]string{"<i>kw</i>"}, "")
	for _, path := range []string{"/accounts/" + itoa(a.acct) + "/reels", a.wfPath(wf, "/edit"), a.wfPath(wf, "/review")} {
		body := a.get(path).Body.String()
		if strings.Contains(body, evil) || strings.Contains(body, "<i>kw</i>") || strings.Contains(body, "<b>") {
			t.Errorf("%s renders user text unescaped", path)
		}
	}
	if body := a.get("/accounts/" + itoa(a.acct) + "/reels").Body.String(); !strings.Contains(body, "&lt;script&gt;x&lt;/script&gt;") {
		t.Errorf("reels page lacks the escaped caption")
	}
}

func TestStatic_AppJSAndCSP(t *testing.T) {
	a := newAPIEnv(t)
	rec := a.get("/static/app.js")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "preview") {
		t.Errorf("app.js = %d", rec.Code)
	}
	wf := a.create(t, "m1")
	rec = a.get(a.wfPath(wf, "/edit"))
	if !strings.Contains(rec.Body.String(), `src="/static/app.js"`) || strings.Contains(rec.Body.String(), "onclick=") {
		t.Errorf("editor must load app.js and use no inline handlers")
	}
	csp := rec.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "img-src 'self' https: data:"} {
		if !strings.Contains(csp, want) {
			t.Errorf("csp = %q lacks %q", csp, want)
		}
	}
}

func TestSetUp_DuplicateShowsMessage(t *testing.T) {
	a := newAPIEnv(t)
	a.fake.SetReelPages(a.acct, metafake.ReelPage{Reels: []meta.Reel{{ID: "m1", Caption: "c", MediaType: "VIDEO", Timestamp: t0}}})
	a.create(t, "m1")
	rec := a.postForm("/accounts/"+itoa(a.acct)+"/workflows", url.Values{"media_id": {"m1"}})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "this reel already has a workflow") ||
		!strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
		t.Errorf("duplicate set up = %d %s", rec.Code, rec.Body)
	}
	rec = a.postForm("/accounts/"+itoa(a.acct)+"/workflows", url.Values{"media_id": {" "}})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "pick a reel") {
		t.Errorf("empty set up = %d %s", rec.Code, rec.Body)
	}
}

func TestEditor_FollowGateSave(t *testing.T) {
	a := newAPIEnv(t)
	wf := a.create(t, "m1")
	form := url.Values{"step1_kind": {"follow_gate"}, "step1_ask_text": {"Follow me first"}, "step1_done_title": {"Done"}, "step1_text": {"ignored"}}
	if rec := a.postForm(a.wfPath(wf, "/edit"), form); rec.Code != http.StatusSeeOther {
		t.Fatalf("save = %d %s", rec.Code, rec.Body)
	}
	if draft, _ := a.draftOf(t, wf); !reflect.DeepEqual(normJSON(t, draft), normJSON(t, steps(followStep))) {
		t.Errorf("draft_steps = %s", draft)
	}
	body := a.get(a.wfPath(wf, "/edit")).Body.String()
	if !strings.Contains(body, "Follow me first") || !strings.Contains(body, `value="Done"`) {
		t.Errorf("editor lacks the follow gate fields")
	}
}
