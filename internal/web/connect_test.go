package web_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/meta/metafake"
	"github.com/million-chat/mc/internal/secret"
	"github.com/million-chat/mc/internal/store"
	"github.com/million-chat/mc/internal/store/storetest"
	"github.com/million-chat/mc/internal/web"
)

const (
	adminURL  = "http://localhost:8081"
	callback  = adminURL + "/auth/instagram/callback"
	plainTok  = "IGAA-plain-token-1"
	igUserID  = "17841400000000001"
	igProfile = "shop_owner"
)

type cenv struct {
	*env
	fake *metafake.Fake
	box  *secret.Box
	svc  *web.Service
	ws   int64
}

func newConnectEnv(t *testing.T) *cenv {
	t.Helper()
	pool := storetest.MigratedDB(t)
	clk := clock.NewFake(t0)
	if err := web.SetPassword(context.Background(), pool, testEmail, testPassword); err != nil {
		t.Fatal(err)
	}
	box, err := secret.NewBox(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	fake := metafake.New()
	fake.SetExchange(meta.TokenGrant{Token: plainTok, ExpiresAt: t0.Add(60 * 24 * time.Hour)})
	fake.SetProfile(meta.Profile{IGUserID: igUserID, Username: igProfile, PictureURL: "https://img.test/p.jpg"})
	d := web.Deps{Pool: pool, Clock: clk, Meta: fake, Accounts: fake, Pages: fake, Box: box, Cfg: web.Config{
		AppSecret: "app-secret", VerifyToken: "verify-token", AdminURL: adminURL, PublicURL: "https://public.example",
	}}
	e := &env{pool: pool, clk: clk, admin: web.AdminHandler(d)}
	c := &cenv{env: e, fake: fake, box: box, svc: web.NewService(d)}
	if err := pool.QueryRow(context.Background(), `SELECT id FROM workspaces ORDER BY id LIMIT 1`).Scan(&c.ws); err != nil {
		t.Fatal(err)
	}
	return c
}

func (c *cenv) grant() meta.TokenGrant {
	return meta.TokenGrant{Token: plainTok, ExpiresAt: t0.Add(60 * 24 * time.Hour)}
}

func (c *cenv) profile() meta.Profile {
	return meta.Profile{IGUserID: igUserID, Username: igProfile, PictureURL: "https://img.test/p.jpg"}
}

func (c *cenv) subscribeCalls() int {
	n := 0
	for _, call := range c.fake.Calls() {
		if call.Kind == metafake.KindSubscribe {
			n++
		}
	}
	return n
}

// otherWorkspace creates a second user and workspace and returns its id.
func (c *cenv) otherWorkspace(t *testing.T) int64 {
	t.Helper()
	var ws int64
	err := c.pool.QueryRow(context.Background(), `WITH u AS (INSERT INTO users (email) VALUES ('b@example.com') RETURNING id)
		INSERT INTO workspaces (owner_id) SELECT id FROM u RETURNING id`).Scan(&ws)
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

func (c *cenv) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := c.pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// startState runs GET /auth/instagram/start and returns the state it stored.
func (c *cenv) startState(t *testing.T, sess *http.Cookie) string {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/auth/instagram/start", nil)
	r.AddCookie(sess)
	rec := c.do(r)
	if rec.Code != http.StatusSeeOther && rec.Code != http.StatusFound {
		t.Fatalf("start = %d, body %s", rec.Code, rec.Body)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if got := loc.Query().Get("redirect_uri"); got != callback {
		t.Fatalf("redirect_uri = %q, want %q", got, callback)
	}
	st := loc.Query().Get("state")
	if len(st) != 64 {
		t.Fatalf("state %q is not 32 bytes of hex", st)
	}
	return st
}

func (c *cenv) callback(sess *http.Cookie, query string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/auth/instagram/callback?"+query, nil)
	if sess != nil {
		r.AddCookie(sess)
	}
	return c.do(r)
}

func TestConnect_New(t *testing.T) {
	c := newConnectEnv(t)
	acct, err := c.svc.Connect(context.Background(), c.ws, c.grant(), c.profile())
	if err != nil {
		t.Fatal(err)
	}
	var enc []byte
	var user, pic, status string
	var connected, subOK *time.Time
	if err := c.pool.QueryRow(context.Background(), `SELECT token_enc, username, picture_url, status, connected_at, last_subscribed_ok FROM ig_accounts WHERE id = $1`, acct).
		Scan(&enc, &user, &pic, &status, &connected, &subOK); err != nil {
		t.Fatal(err)
	}
	if len(enc) == 0 || bytes.Contains(enc, []byte(plainTok)) {
		t.Errorf("token_enc = %q, want ciphertext", enc)
	}
	tok, _, err := store.LoadToken(context.Background(), c.pool, c.box, acct, t0)
	if err != nil || tok != plainTok {
		t.Errorf("LoadToken = %q, %v", tok, err)
	}
	if user != igProfile || connected == nil || !connected.Equal(t0) || status != "active" {
		t.Errorf("row = %q %v %q", user, connected, status)
	}
	if subOK == nil || !subOK.Equal(t0) {
		t.Errorf("last_subscribed_ok = %v, want %v", subOK, t0)
	}
	if n := c.count(t, `SELECT count(*) FROM rate_buckets WHERE ig_account_id = $1`, acct); n != 6 {
		t.Errorf("rate_buckets = %d, want 6", n)
	}
	if n := c.subscribeCalls(); n != 1 {
		t.Errorf("Subscribe calls = %d, want 1", n)
	}
}

func TestConnect_SubscribeFails(t *testing.T) {
	c := newConnectEnv(t)
	c.fake.Script(metafake.KindSubscribe, "", errors.New("boom"))
	acct, err := c.svc.Connect(context.Background(), c.ws, c.grant(), c.profile())
	if err != nil {
		t.Fatal(err)
	}
	var status string
	var subOK *time.Time
	if err := c.pool.QueryRow(context.Background(), `SELECT status, last_subscribed_ok FROM ig_accounts WHERE id = $1`, acct).Scan(&status, &subOK); err != nil {
		t.Fatal(err)
	}
	if status != "unsubscribed" || subOK != nil {
		t.Errorf("status %q, last_subscribed_ok %v; want unsubscribed, nil", status, subOK)
	}
}

func TestConnect_Reconnect(t *testing.T) {
	c := newConnectEnv(t)
	acct, err := c.svc.Connect(context.Background(), c.ws, c.grant(), c.profile())
	if err != nil {
		t.Fatal(err)
	}
	c.exec(t, `UPDATE ig_accounts SET status = 'token_unreadable' WHERE id = $1`, acct)
	c.exec(t, `UPDATE rate_buckets SET paused_until = $2 WHERE ig_account_id = $1 AND limit_kind = 'all'`, acct, t0.Add(store.AccountPauseUntilReconnect))
	c.clk.Advance(time.Hour)
	g := meta.TokenGrant{Token: "IGAA-new-token", ExpiresAt: t0.Add(90 * 24 * time.Hour)}
	acct2, err := c.svc.Connect(context.Background(), c.ws, g, c.profile())
	if err != nil || acct2 != acct {
		t.Fatalf("reconnect = %d, %v; want %d", acct2, err, acct)
	}
	tok, _, err := store.LoadToken(context.Background(), c.pool, c.box, acct, c.clk.Now())
	if err != nil || tok != "IGAA-new-token" {
		t.Errorf("token after reconnect = %q, %v", tok, err)
	}
	if n := c.count(t, `SELECT count(*) FROM ig_accounts WHERE id = $1 AND status = 'active'`, acct); n != 1 {
		t.Error("status not active after reconnect")
	}
	if n := c.count(t, `SELECT count(*) FROM rate_buckets WHERE ig_account_id = $1 AND limit_kind = 'all' AND paused_until IS NULL`, acct); n != 1 {
		t.Error("reconnect pause not lifted")
	}
	if n := c.count(t, `SELECT count(*) FROM rate_buckets WHERE ig_account_id = $1`, acct); n != 6 {
		t.Errorf("rate_buckets = %d, want 6", n)
	}
}

func TestConnect_Reconnect_KeepsShortPause(t *testing.T) {
	c := newConnectEnv(t)
	acct, err := c.svc.Connect(context.Background(), c.ws, c.grant(), c.profile())
	if err != nil {
		t.Fatal(err)
	}
	until := t0.Add(24 * time.Hour) // a 368 pause
	c.exec(t, `UPDATE rate_buckets SET paused_until = $2 WHERE ig_account_id = $1 AND limit_kind = 'all'`, acct, until)
	if _, err := c.svc.Connect(context.Background(), c.ws, c.grant(), c.profile()); err != nil {
		t.Fatal(err)
	}
	var got *time.Time
	if err := c.pool.QueryRow(context.Background(), `SELECT paused_until FROM rate_buckets WHERE ig_account_id = $1 AND limit_kind = 'all'`, acct).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got == nil || !got.Equal(until) {
		t.Errorf("paused_until = %v, want %v kept", got, until)
	}
}

func TestConnect_OtherWorkspace(t *testing.T) {
	c := newConnectEnv(t)
	other := c.otherWorkspace(t)
	c.exec(t, `INSERT INTO ig_accounts (workspace_id, ig_user_id, token_enc, status, username) VALUES ($1, $2, '\x01', 'active', 'theirs')`, other, igUserID)

	_, err := c.svc.Connect(context.Background(), c.ws, c.grant(), c.profile())
	if !errors.Is(err, web.ErrConnectedElsewhere) {
		t.Fatalf("err = %v, want ErrConnectedElsewhere", err)
	}
	if n := c.count(t, `SELECT count(*) FROM ig_accounts WHERE workspace_id = $1 AND username = 'theirs' AND token_enc = '\x01' AND status = 'active'`, other); n != 1 {
		t.Error("the other workspace's row changed")
	}
	if n := c.count(t, `SELECT count(*) FROM ig_accounts`); n != 1 {
		t.Errorf("ig_accounts = %d, want 1", n)
	}
	if n := c.subscribeCalls(); n != 0 {
		t.Errorf("Subscribe calls = %d, want 0", n)
	}

	// Through the callback page.
	sess, _ := c.signIn(t)
	st := c.startState(t, sess)
	rec := c.callback(sess, "code=abc&state="+st)
	if !strings.Contains(rec.Body.String(), "Disconnect it there first.") {
		t.Errorf("callback page = %d %q", rec.Code, rec.Body)
	}
}

func TestConnect_UsedElsewhere(t *testing.T) {
	c := newConnectEnv(t)
	other := c.otherWorkspace(t)
	c.exec(t, `INSERT INTO ig_accounts (workspace_id, ig_user_id, status, username) VALUES ($1, $2, 'disconnected', 'theirs')`, other, igUserID)
	_, err := c.svc.Connect(context.Background(), c.ws, c.grant(), c.profile())
	if !errors.Is(err, web.ErrUsedElsewhere) || errors.Is(err, web.ErrConnectedElsewhere) {
		t.Fatalf("err = %v, want ErrUsedElsewhere", err)
	}
	if n := c.count(t, `SELECT count(*) FROM ig_accounts WHERE workspace_id = $1 AND username = 'theirs' AND status = 'disconnected' AND token_enc IS NULL`, other); n != 1 {
		t.Error("the foreign row changed")
	}
	if n := c.count(t, `SELECT count(*) FROM rate_buckets`); n != 0 {
		t.Error("buckets were created")
	}
	sess, _ := c.signIn(t)
	rec := c.callback(sess, "code=abc&state="+c.startState(t, sess))
	if !strings.Contains(rec.Body.String(), "Moving it between workspaces is not supported yet.") {
		t.Errorf("page = %d %q", rec.Code, rec.Body)
	}
}

func TestConnect_EmptyUserID(t *testing.T) {
	c := newConnectEnv(t)
	p := c.profile()
	p.IGUserID = ""
	if _, err := c.svc.Connect(context.Background(), c.ws, c.grant(), p); err == nil {
		t.Fatal("want an error")
	}
	c.fake.SetProfile(p)
	sess, _ := c.signIn(t)
	rec := c.callback(sess, "code=abc&state="+c.startState(t, sess))
	if rec.Code == http.StatusSeeOther || !strings.Contains(rec.Body.String(), "Try again") {
		t.Errorf("callback = %d", rec.Code)
	}
	if n := c.count(t, `SELECT count(*) FROM ig_accounts`); n != 0 {
		t.Errorf("ig_accounts = %d, want 0", n)
	}
}

func TestCallback_Success(t *testing.T) {
	c := newConnectEnv(t)
	sess, _ := c.signIn(t)
	st := c.startState(t, sess)
	rec := c.callback(sess, "code=the-code&state="+st)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("callback = %d %s", rec.Code, rec.Body)
	}
	if n := c.count(t, `SELECT count(*) FROM ig_accounts WHERE ig_user_id = $1 AND status = 'active'`, igUserID); n != 1 {
		t.Error("account not connected")
	}
	if n := c.count(t, `SELECT count(*) FROM oauth_states`); n != 0 {
		t.Error("state not deleted")
	}
}

func TestCallback_SignedOut(t *testing.T) {
	c := newConnectEnv(t)
	for _, p := range []string{"/auth/instagram/start", "/auth/instagram/callback?code=a&state=b"} {
		rec := c.do(httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
			t.Errorf("%s = %d to %q, want 303 to /login", p, rec.Code, rec.Header().Get("Location"))
		}
	}
}

func TestCallback_BadState(t *testing.T) {
	cases := []struct {
		name  string
		query func(t *testing.T, c *cenv, sess *http.Cookie) string
	}{
		{"missing state", func(t *testing.T, c *cenv, sess *http.Cookie) string { return "code=abc" }},
		{"unknown state", func(t *testing.T, c *cenv, sess *http.Cookie) string {
			return "code=abc&state=" + strings.Repeat("a", 64)
		}},
		{"reused state", func(t *testing.T, c *cenv, sess *http.Cookie) string {
			st := c.startState(t, sess)
			if rec := c.callback(sess, "error=access_denied&state="+st); rec.Code == http.StatusSeeOther {
				t.Fatal("first use should not succeed")
			}
			return "code=abc&state=" + st
		}},
		{"old state", func(t *testing.T, c *cenv, sess *http.Cookie) string {
			st := c.startState(t, sess)
			c.clk.Advance(10*time.Minute + time.Second)
			return "code=abc&state=" + st
		}},
		{"other session", func(t *testing.T, c *cenv, sess *http.Cookie) string {
			st := c.startState(t, sess)
			other, _ := c.signIn(t)
			*sess = *other
			return "code=abc&state=" + st
		}},
		{"access denied", func(t *testing.T, c *cenv, sess *http.Cookie) string {
			return "error=access_denied&error_reason=user_denied&state=" + c.startState(t, sess)
		}},
		{"exchange fails", func(t *testing.T, c *cenv, sess *http.Cookie) string {
			c.fake.Script(metafake.KindExchangeCode, "", errors.New("bad code"))
			return "code=abc&state=" + c.startState(t, sess)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newConnectEnv(t)
			sess, _ := c.signIn(t)
			q := tc.query(t, c, sess)
			rec := c.callback(sess, q)
			if rec.Code == http.StatusSeeOther || rec.Code == http.StatusOK {
				t.Fatalf("code = %d, want an error status", rec.Code)
			}
			body := rec.Body.String()
			if !strings.Contains(body, "Try again") || !strings.Contains(body, `href="/auth/instagram/start"`) {
				t.Errorf("page lacks a Try again link: %s", body)
			}
			if strings.Contains(body, plainTok) {
				t.Error("page shows a token")
			}
			if n := c.count(t, `SELECT count(*) FROM ig_accounts`); n != 0 {
				t.Errorf("ig_accounts = %d, want 0", n)
			}
		})
	}
}

func disconnectReq(sess *http.Cookie, csrf string, id int64) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/api/accounts/"+strconv.FormatInt(id, 10)+"/disconnect", nil)
	r.AddCookie(sess)
	r.Header.Set("X-CSRF-Token", csrf)
	return r
}

func TestDisconnect(t *testing.T) {
	c := newConnectEnv(t)
	ctx := context.Background()
	acct, err := c.svc.Connect(ctx, c.ws, c.grant(), c.profile())
	if err != nil {
		t.Fatal(err)
	}
	c.exec(t, `INSERT INTO workflows (ig_account_id, media_id, status) VALUES ($1, 'm1', 'active'), ($1, 'm2', 'paused'), ($1, 'm3', 'unpublished')`, acct)

	c.exec(t, `INSERT INTO contacts (ig_account_id, ig_user_id) VALUES ($1, 'c1')`, acct)
	c.exec(t, `INSERT INTO runs (workflow_id, ig_account_id, contact_id, origin, state, step, limit_kind, created_at, due_at)
		SELECT w.id, $1, ct.id, 'comment', 'Queued', 'greeting', 'private_reply', $2, $2
		FROM workflows w, contacts ct WHERE w.ig_account_id = $1 AND w.media_id = 'm1' AND ct.ig_account_id = $1`, acct, t0)

	sess, csrf := c.signIn(t)
	rec := c.do(disconnectReq(sess, csrf, acct))
	if n := c.count(t, `SELECT count(*) FROM runs WHERE ig_account_id = $1 AND state = 'Expired' AND expired_by = 'unpublish'`, acct); rec.Code == http.StatusOK && n != 1 {
		t.Errorf("expired-by-unpublish runs = %d, want 1", n)
	}
	if rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
		t.Fatalf("disconnect = %d %s", rec.Code, rec.Body)
	}
	if n := c.count(t, `SELECT count(*) FROM ig_accounts WHERE id = $1 AND token_enc IS NULL AND token_expires_at IS NULL AND status = 'disconnected'`, acct); n != 1 {
		t.Error("token not cleared or status not disconnected")
	}
	if n := c.count(t, `SELECT count(*) FROM workflows WHERE ig_account_id = $1 AND status = 'unpublished'`, acct); n != 3 {
		t.Errorf("unpublished workflows = %d, want 3", n)
	}
	var until *time.Time
	if err := c.pool.QueryRow(ctx, `SELECT paused_until FROM rate_buckets WHERE ig_account_id = $1 AND limit_kind = 'all'`, acct).Scan(&until); err != nil {
		t.Fatal(err)
	}
	if until == nil || until.Before(t0.Add(store.AccountPauseUntilReconnect)) {
		t.Errorf("paused_until = %v, want >= %v", until, t0.Add(store.AccountPauseUntilReconnect))
	}
}

func TestDisconnect_OtherWorkspace404AndCSRF(t *testing.T) {
	c := newConnectEnv(t)
	ctx := context.Background()
	acct, err := c.svc.Connect(ctx, c.ws, c.grant(), c.profile())
	if err != nil {
		t.Fatal(err)
	}
	sess, csrf := c.signIn(t)

	// No CSRF header: 403.
	r := disconnectReq(sess, "", acct)
	r.Header.Del("X-CSRF-Token")
	if rec := c.do(r); rec.Code != http.StatusForbidden {
		t.Errorf("no csrf = %d, want 403", rec.Code)
	}
	// An id in no workspace of this session.
	other := c.otherWorkspace(t)
	var theirs int64
	if err := c.pool.QueryRow(ctx, `INSERT INTO ig_accounts (workspace_id, ig_user_id, token_enc) VALUES ($1, 'other-ig', '\x01') RETURNING id`, other).Scan(&theirs); err != nil {
		t.Fatal(err)
	}
	if rec := c.do(disconnectReq(sess, csrf, theirs)); rec.Code != http.StatusNotFound {
		t.Errorf("other workspace = %d, want 404", rec.Code)
	}
	if n := c.count(t, `SELECT count(*) FROM ig_accounts WHERE id = $1 AND token_enc IS NOT NULL AND status = 'active'`, theirs); n != 1 {
		t.Error("other workspace's account changed")
	}
}
