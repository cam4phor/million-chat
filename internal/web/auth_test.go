package web_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/store/storetest"
	"github.com/million-chat/mc/internal/web"
)

const (
	testEmail    = "owner@example.com"
	testPassword = "correct horse battery"
)

var t0 = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

type env struct {
	pool  *pgxpool.Pool
	clk   *clock.Fake
	admin http.Handler
}

func newEnv(t *testing.T) *env {
	t.Helper()
	pool := storetest.MigratedDB(t)
	clk := clock.NewFake(t0)
	if err := web.SetPassword(context.Background(), pool, testEmail, testPassword); err != nil {
		t.Fatal(err)
	}
	d := web.Deps{Pool: pool, Clock: clk, Cfg: web.Config{
		AppSecret: "app-secret", VerifyToken: "verify-token",
		AdminURL: "http://localhost:8081", PublicURL: "https://public.example",
	}}
	return &env{pool: pool, clk: clk, admin: web.AdminHandler(d)}
}

func (e *env) do(r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	e.admin.ServeHTTP(rec, r)
	return rec
}

func cookie(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// login runs the login form: GET /login for the pre-session CSRF cookie,
// then POST /auth/login with it.
func (e *env) login(t *testing.T, email, password string) *httptest.ResponseRecorder {
	t.Helper()
	page := e.do(httptest.NewRequest(http.MethodGet, "/login", nil))
	if page.Code != http.StatusOK {
		t.Fatalf("GET /login = %d", page.Code)
	}
	pre := cookie(page, "mc_csrf_pre")
	if pre == nil {
		t.Fatal("GET /login set no mc_csrf_pre cookie")
	}
	form := url.Values{"email": {email}, "password": {password}, "csrf": {pre.Value}}
	r := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(pre)
	return e.do(r)
}

// signIn logs in and returns the session cookie and the session's CSRF token.
func (e *env) signIn(t *testing.T) (*http.Cookie, string) {
	t.Helper()
	rec := e.login(t, testEmail, testPassword)
	c := cookie(rec, "mc_session")
	if rec.Code != http.StatusSeeOther || c == nil {
		t.Fatalf("login = %d, cookie %v; body %s", rec.Code, c, rec.Body)
	}
	var csrf string
	if err := e.pool.QueryRow(context.Background(), `SELECT csrf FROM sessions WHERE id = $1`, c.Value).Scan(&csrf); err != nil {
		t.Fatal(err)
	}
	return c, csrf
}

func (e *env) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPublicListener_OnlyPublicRoutes(t *testing.T) {
	pool := storetest.MigratedDB(t)
	h := web.PublicHandler(web.Deps{Pool: pool, Clock: clock.NewFake(t0), Cfg: web.Config{AppSecret: "s", VerifyToken: "verify-token"}})
	for _, p := range []string{"/api/accounts", "/metrics", "/", "/login", "/meta", "/meta/", "/meta/other"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("public GET %s = %d, want 404", p, rec.Code)
		}
	}
	for _, p := range []string{"/meta/deauth", "/meta/delete"} { // POST-only
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("public GET %s = %d, want 405", p, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/webhook?hub.mode=subscribe&hub.verify_token=verify-token&hub.challenge=4242", nil))
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "4242" {
		t.Errorf("public GET /webhook challenge = %d %q, want 200 4242", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("public GET /healthz = %d, want 200", rec.Code)
	}
}

func TestAdminListener_Healthz(t *testing.T) {
	e := newEnv(t)
	if rec := e.do(httptest.NewRequest(http.MethodGet, "/healthz", nil)); rec.Code != http.StatusOK {
		t.Fatalf("admin GET /healthz = %d, want 200", rec.Code)
	}
}

func TestLogin(t *testing.T) {
	e := newEnv(t)

	rec := e.login(t, testEmail, testPassword)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("right password = %d to %q, want 303 to /", rec.Code, rec.Header().Get("Location"))
	}
	c := cookie(rec, "mc_session")
	if c == nil || len(c.Value) != 64 {
		t.Fatalf("mc_session cookie = %+v, want 32 random bytes in hex", c)
	}
	if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Secure {
		t.Errorf("cookie HttpOnly=%v SameSite=%v Secure=%v, want true, Lax, false (http admin URL)", c.HttpOnly, c.SameSite, c.Secure)
	}
	if n := e.count(t, `SELECT count(*) FROM sessions s JOIN workspaces w ON w.id = s.workspace_id JOIN users u ON u.id = w.owner_id AND u.id = s.user_id WHERE s.id = $1 AND u.email = $2`, c.Value, testEmail); n != 1 {
		t.Fatalf("session rows for the owner's workspace = %d, want 1", n)
	}

	wrong := e.login(t, testEmail, "not the password at all")
	unknown := e.login(t, "nobody@example.com", testPassword)
	for name, r := range map[string]*httptest.ResponseRecorder{"wrong password": wrong, "unknown email": unknown} {
		if r.Code != http.StatusUnauthorized {
			t.Errorf("%s = %d, want 401", name, r.Code)
		}
		if !strings.Contains(r.Body.String(), "Wrong email or password.") {
			t.Errorf("%s body lacks the shared message: %s", name, r.Body)
		}
		if cookie(r, "mc_session") != nil {
			t.Errorf("%s set a session cookie", name)
		}
	}
	if withoutToken(wrong.Body.String()) != withoutToken(unknown.Body.String()) {
		t.Error("wrong password and unknown email pages differ")
	}
}

var csrfField = regexp.MustCompile(`name="csrf" value="[0-9a-f]*"`)

// withoutToken drops the form's pre-session token, which differs per browser.
func withoutToken(body string) string { return csrfField.ReplaceAllString(body, "") }

func TestLogin_SecureCookieForHTTPSAdminURL(t *testing.T) {
	pool := storetest.MigratedDB(t)
	if err := web.SetPassword(context.Background(), pool, testEmail, testPassword); err != nil {
		t.Fatal(err)
	}
	e := &env{pool: pool, clk: clock.NewFake(t0)}
	e.admin = web.AdminHandler(web.Deps{Pool: pool, Clock: e.clk, Cfg: web.Config{AdminURL: "https://admin.example", Secure: true}})
	c := cookie(e.login(t, testEmail, testPassword), "mc_session")
	if c == nil || !c.Secure {
		t.Fatalf("mc_session = %+v, want Secure", c)
	}
}

func TestLogin_RequiresPreSessionCSRF(t *testing.T) {
	e := newEnv(t)
	form := url.Values{"email": {testEmail}, "password": {testPassword}, "csrf": {"forged"}}
	r := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(&http.Cookie{Name: "mc_csrf_pre", Value: "something-else"})
	if rec := e.do(r); rec.Code != http.StatusForbidden {
		t.Fatalf("login with mismatched pre-session token = %d, want 403", rec.Code)
	}
}

func TestLogin_RateLimit(t *testing.T) {
	e := newEnv(t)
	for i := range 5 {
		if rec := e.login(t, testEmail, "wrong password "+string(rune('a'+i))); rec.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d = %d, want 401", i+1, rec.Code)
		}
		e.clk.Advance(time.Minute)
	}
	if rec := e.login(t, testEmail, testPassword); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("6th try with the right password = %d, want 429", rec.Code)
	}
	// The first failure was 5 minutes ago; 15 minutes after the last one
	// every failure has aged out.
	e.clk.Advance(15 * time.Minute)
	if rec := e.login(t, testEmail, testPassword); rec.Code != http.StatusSeeOther {
		t.Fatalf("after 15 minutes = %d, want 303", rec.Code)
	}
}

func TestLogin_RateLimitPerIP(t *testing.T) {
	e := newEnv(t)
	for i := range 20 {
		email := "nobody" + string(rune('a'+i)) + "@example.com"
		if rec := e.login(t, email, "whatever-password"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d = %d, want 401", i+1, rec.Code)
		}
	}
	if rec := e.login(t, testEmail, testPassword); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("21st try from one IP = %d, want 429", rec.Code)
	}
}

func TestSession_Required(t *testing.T) {
	e := newEnv(t)
	rec := e.do(httptest.NewRequest(http.MethodGet, "/api/accounts", nil))
	if rec.Code != http.StatusUnauthorized || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("/api/accounts without a session = %d %q, want 401 JSON", rec.Code, rec.Header().Get("Content-Type"))
	}
	var body struct{ Error string }
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Error == "" {
		t.Fatalf("body %q: want {\"error\": ...}", rec.Body)
	}
	rec = e.do(httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("/ without a session = %d to %q, want 303 to /login", rec.Code, rec.Header().Get("Location"))
	}

	c, _ := e.signIn(t)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(c)
	if rec := e.do(r); rec.Code != http.StatusOK {
		t.Fatalf("/ with a session = %d, want 200", rec.Code)
	}
}

func TestCSRF(t *testing.T) {
	e := newEnv(t)
	c, token := e.signIn(t)

	api := func(header string) int {
		r := httptest.NewRequest(http.MethodPost, "/api/workflows", strings.NewReader(`{}`))
		r.AddCookie(c)
		if header != "" {
			r.Header.Set("X-CSRF-Token", header)
		}
		return e.do(r).Code
	}
	if code := api(""); code != http.StatusForbidden {
		t.Errorf("API POST without X-CSRF-Token = %d, want 403", code)
	}
	if code := api("wrong"); code != http.StatusForbidden {
		t.Errorf("API POST with a wrong X-CSRF-Token = %d, want 403", code)
	}
	if code := api(token); code == http.StatusForbidden {
		t.Errorf("API POST with the session's token = 403")
	}

	page := func(csrf string) int {
		form := url.Values{}
		if csrf != "" {
			form.Set("csrf", csrf)
		}
		r := httptest.NewRequest(http.MethodPost, "/auth/logout", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(c)
		return e.do(r).Code
	}
	if code := page(""); code != http.StatusForbidden {
		t.Errorf("form POST without csrf = %d, want 403", code)
	}
	if code := page("wrong"); code != http.StatusForbidden {
		t.Errorf("form POST with a wrong csrf = %d, want 403", code)
	}
	if n := e.count(t, `SELECT count(*) FROM sessions WHERE id = $1`, c.Value); n != 1 {
		t.Fatalf("a refused logout removed the session")
	}
}

func TestSession_IdleExpiry(t *testing.T) {
	e := newEnv(t)
	c, _ := e.signIn(t)
	get := func() int {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.AddCookie(c)
		return e.do(r).Code
	}

	// Use within the idle window keeps the session alive.
	e.clk.Advance(6 * 24 * time.Hour)
	if code := get(); code != http.StatusOK {
		t.Fatalf("after 6 days = %d, want 200", code)
	}
	e.clk.Advance(7*24*time.Hour + time.Second)
	if code := get(); code != http.StatusSeeOther {
		t.Fatalf("last seen 7 days + 1 s ago = %d, want 303 to /login", code)
	}
	if n := e.count(t, `SELECT count(*) FROM sessions WHERE id = $1`, c.Value); n != 0 {
		t.Errorf("expired session row still there")
	}
}

func TestLogout(t *testing.T) {
	e := newEnv(t)
	c, token := e.signIn(t)
	form := url.Values{"csrf": {token}}
	r := httptest.NewRequest(http.MethodPost, "/auth/logout", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(c)
	rec := e.do(r)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("logout = %d to %q, want 303 to /login", rec.Code, rec.Header().Get("Location"))
	}
	if n := e.count(t, `SELECT count(*) FROM sessions WHERE id = $1`, c.Value); n != 0 {
		t.Fatalf("session row still there after logout")
	}
	if cl := cookie(rec, "mc_session"); cl == nil || cl.MaxAge >= 0 {
		t.Errorf("logout did not clear the cookie: %+v", cl)
	}
}

func TestFromContext_Empty(t *testing.T) {
	if _, ok := web.FromContext(context.Background()); ok {
		t.Fatal("FromContext on a bare context = ok")
	}
}

// Idle expiry slides in the browser too: a request that moves last_seen_at
// re-issues the cookie with a full 7-day MaxAge, so an active user stays
// signed in past 7 days from login.
func TestSession_CookieSlides(t *testing.T) {
	e := newEnv(t)
	c, _ := e.signIn(t)
	for day := 1; day <= 3; day++ {
		e.clk.Advance(5 * 24 * time.Hour)
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.AddCookie(c)
		rec := e.do(r)
		if rec.Code != http.StatusOK {
			t.Fatalf("after %d days of activity = %d, want 200", 5*day, rec.Code)
		}
		fresh := cookie(rec, "mc_session")
		if fresh == nil || fresh.Value != c.Value || fresh.MaxAge != 7*24*60*60 || !fresh.HttpOnly || fresh.SameSite != http.SameSiteLaxMode {
			t.Fatalf("after %d days: re-issued cookie = %+v, want the same id with MaxAge 7 days", 5*day, fresh)
		}
	}
}

// The limit holds under concurrency: of 20 parallel wrong guesses for one
// email, at most 5 reach the password check (401); the rest get 429.
func TestLogin_RateLimitConcurrent(t *testing.T) {
	e := newEnv(t)
	codes := make(chan int, 20)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			codes <- e.loginNoFatal(testEmail, fmt.Sprintf("wrong password %02d", i))
		})
	}
	wg.Wait()
	close(codes)
	got := map[int]int{}
	for c := range codes {
		got[c]++
	}
	if got[http.StatusUnauthorized] > 5 || got[http.StatusUnauthorized]+got[http.StatusTooManyRequests] != 20 {
		t.Fatalf("codes = %v, want at most 5 × 401 and the rest 429", got)
	}
	if rec := e.login(t, testEmail, testPassword); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("right password after the burst = %d, want 429", rec.Code)
	}
}

// loginNoFatal is login for goroutines: it returns the status, or 0.
func (e *env) loginNoFatal(email, password string) int {
	page := e.do(httptest.NewRequest(http.MethodGet, "/login", nil))
	pre := cookie(page, "mc_csrf_pre")
	if pre == nil {
		return 0
	}
	form := url.Values{"email": {email}, "password": {password}, "csrf": {pre.Value}}
	r := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(pre)
	return e.do(r).Code
}
