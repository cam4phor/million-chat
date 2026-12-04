package web_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/store"
)

const pageCallbackURL = adminURL + "/auth/facebook/callback"

var (
	otherPage  = meta.Page{ID: "P-other", Name: "Other Page", Token: "EAA-other", IGUserID: "1784999"}
	linkedPage = meta.Page{ID: "P-shop", Name: "Shop Page", Token: "EAA-shop-page-token", IGUserID: igUserID}
)

func (c *cenv) connected(t *testing.T) int64 {
	t.Helper()
	acct, err := c.svc.Connect(context.Background(), c.ws, c.grant(), c.profile())
	if err != nil {
		t.Fatal(err)
	}
	return acct
}

// pageStart runs GET /auth/facebook/start for acct and returns the response.
func (c *cenv) pageStart(sess *http.Cookie, acct string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/auth/facebook/start?account="+acct, nil)
	r.AddCookie(sess)
	return c.do(r)
}

func (c *cenv) pageState(t *testing.T, sess *http.Cookie, acct int64) string {
	t.Helper()
	rec := c.pageStart(sess, strconv.FormatInt(acct, 10))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("start = %d %s", rec.Code, rec.Body)
	}
	loc, _ := url.Parse(rec.Header().Get("Location"))
	if loc.Host != "facebook.fake.test" || loc.Query().Get("redirect_uri") != pageCallbackURL {
		t.Fatalf("redirect = %s", loc)
	}
	return loc.Query().Get("state")
}

func (c *cenv) pageCallback(sess *http.Cookie, query string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/auth/facebook/callback?"+query, nil)
	r.AddCookie(sess)
	return c.do(r)
}

func (c *cenv) postForm(sess *http.Cookie, csrf, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(url.Values{"csrf": {csrf}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(sess)
	return c.do(r)
}

func (c *cenv) settings(sess *http.Cookie) string {
	r := httptest.NewRequest(http.MethodGet, "/settings", nil)
	r.AddCookie(sess)
	return c.do(r).Body.String()
}

func TestLinkPage_Flow(t *testing.T) {
	c := newConnectEnv(t)
	acct := c.connected(t)
	sess, csrf := c.signIn(t)
	if body := c.settings(sess); !strings.Contains(body, "/auth/facebook/start?account="+strconv.FormatInt(acct, 10)) {
		t.Fatalf("settings has no Connect Facebook Page link: %s", body)
	}

	c.fake.SetPages(otherPage, linkedPage)
	st := c.pageState(t, sess, acct)
	rec := c.pageCallback(sess, "code=fb-code&state="+st)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings" {
		t.Fatalf("callback = %d %s", rec.Code, rec.Body)
	}
	pageID, tok, err := store.LoadPageToken(context.Background(), c.pool, c.box, acct)
	if err != nil || pageID != linkedPage.ID || tok != linkedPage.Token {
		t.Fatalf("stored page = %q %q %v", pageID, tok, err)
	}
	var raw []byte
	if err := c.pool.QueryRow(context.Background(), `SELECT page_token_enc FROM ig_accounts WHERE id = $1`, acct).Scan(&raw); err != nil || bytes.Contains(raw, []byte(linkedPage.Token)) {
		t.Fatalf("page token stored in the clear (%v)", err)
	}
	body := c.settings(sess)
	if !strings.Contains(body, "Shop Page") || !strings.Contains(body, "Unlink Page") {
		t.Fatalf("settings does not show the linked Page: %s", body)
	}

	rec = c.postForm(sess, csrf, "/settings/accounts/"+strconv.FormatInt(acct, 10)+"/page/unlink")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("unlink = %d %s", rec.Code, rec.Body)
	}
	if n := c.count(t, `SELECT count(*) FROM ig_accounts WHERE id = $1 AND page_id IS NULL AND page_token_enc IS NULL AND status = 'active'`, acct); n != 1 {
		t.Error("page not unlinked, or the account changed")
	}
}

func TestLinkPage_NoLinkedPage(t *testing.T) {
	c := newConnectEnv(t)
	acct := c.connected(t)
	sess, _ := c.signIn(t)
	c.fake.SetPages(otherPage)
	rec := c.pageCallback(sess, "code=fb-code&state="+c.pageState(t, sess, acct))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Meta Business Suite") {
		t.Fatalf("callback = %d %s", rec.Code, rec.Body)
	}
	if n := c.count(t, `SELECT count(*) FROM ig_accounts WHERE page_id IS NOT NULL`); n != 0 {
		t.Error("a page was stored")
	}
}

func TestLinkPage_StatesDoNotCross(t *testing.T) {
	c := newConnectEnv(t)
	acct := c.connected(t)
	sess, _ := c.signIn(t)
	c.fake.SetPages(linkedPage)

	igState := c.startState(t, sess)
	if rec := c.pageCallback(sess, "code=x&state="+igState); rec.Code != http.StatusBadRequest {
		t.Errorf("Instagram state on the Facebook callback = %d", rec.Code)
	}
	fbState := c.pageState(t, sess, acct)
	if rec := c.callback(sess, "code=x&state="+fbState); rec.Code != http.StatusBadRequest {
		t.Errorf("Facebook state on the Instagram callback = %d", rec.Code)
	}
	if n := c.count(t, `SELECT count(*) FROM ig_accounts WHERE page_id IS NOT NULL`); n != 0 {
		t.Error("a page was stored")
	}
}

func TestLinkPage_DeniedOrOtherWorkspace(t *testing.T) {
	c := newConnectEnv(t)
	acct := c.connected(t)
	sess, csrf := c.signIn(t)
	if rec := c.pageCallback(sess, "error=access_denied&state="+c.pageState(t, sess, acct)); rec.Code != http.StatusBadRequest {
		t.Errorf("denied = %d", rec.Code)
	}
	if rec := c.pageStart(sess, "abc"); rec.Code != http.StatusNotFound {
		t.Errorf("bad id = %d", rec.Code)
	}

	other := c.otherWorkspace(t)
	c.exec(t, `INSERT INTO ig_accounts (workspace_id, ig_user_id) VALUES ($1, '1784other')`, other)
	var foreign int64
	if err := c.pool.QueryRow(context.Background(), `SELECT id FROM ig_accounts WHERE ig_user_id = '1784other'`).Scan(&foreign); err != nil {
		t.Fatal(err)
	}
	if rec := c.pageStart(sess, strconv.FormatInt(foreign, 10)); rec.Code != http.StatusNotFound {
		t.Errorf("foreign start = %d", rec.Code)
	}
	if rec := c.postForm(sess, csrf, "/settings/accounts/"+strconv.FormatInt(foreign, 10)+"/page/unlink"); rec.Code != http.StatusNotFound {
		t.Errorf("foreign unlink = %d", rec.Code)
	}
	if rec := c.postForm(sess, "wrong", "/settings/accounts/"+strconv.FormatInt(acct, 10)+"/page/unlink"); rec.Code != http.StatusForbidden {
		t.Errorf("bad csrf unlink = %d", rec.Code)
	}
}

func TestDisconnect_UnlinksPage(t *testing.T) {
	c := newConnectEnv(t)
	acct := c.connected(t)
	if err := store.SavePageToken(context.Background(), c.pool, c.box, acct, "P", "Page", "tok"); err != nil {
		t.Fatal(err)
	}
	if err := c.svc.Disconnect(context.Background(), c.ws, acct); err != nil {
		t.Fatal(err)
	}
	if n := c.count(t, `SELECT count(*) FROM ig_accounts WHERE id = $1 AND page_id IS NULL AND page_token_enc IS NULL`, acct); n != 1 {
		t.Error("disconnect left the page token")
	}
	sess, _ := c.signIn(t)
	if rec := c.pageStart(sess, strconv.FormatInt(acct, 10)); rec.Code != http.StatusNotFound {
		t.Errorf("start on a disconnected account = %d", rec.Code)
	}
}
