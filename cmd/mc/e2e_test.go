package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/ingest"
	"github.com/million-chat/mc/internal/store/storetest"
)

// fakeCall is one request the fake Graph server received.
type fakeCall struct {
	Method, Path, Query string
	Body                []byte
}

// fakeIG is a local stand-in for Instagram: the authorize page, the code
// exchange, the profile read, the subscribe calls, the reels list, comments,
// follow check, conversations, the Send API and the replies edge. It records
// every call.
type fakeIG struct {
	srv    *httptest.Server
	mu     sync.Mutex
	calls  []fakeCall
	nextID int
}

const (
	fakeVersion = "v1.0"
	fakeIGUser  = "17841000000000001"
	fakeFan     = "fan_1001"
)

func newFakeIG(t *testing.T) *fakeIG {
	f := &fakeIG{}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeIG) record(r *http.Request, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fakeCall{r.Method, r.URL.Path, r.URL.RawQuery, body})
}

func (f *fakeIG) id(prefix string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	return fmt.Sprintf("%s_%d", prefix, f.nextID)
}

func (f *fakeIG) snapshot() []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeCall(nil), f.calls...)
}

func (f *fakeIG) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.record(r, body)
	reply := func(v any) { w.Header().Set("Content-Type", "application/json"); _ = json.NewEncoder(w).Encode(v) }
	p := strings.Trim(r.URL.Path, "/")
	switch {
	case p == "authorize": // the user "approves": back to redirect_uri with a code
		q := r.URL.Query()
		back := q.Get("redirect_uri") + "?" + url.Values{"code": {"fake-code"}, "state": {q.Get("state")}}.Encode()
		http.Redirect(w, r, back, http.StatusFound)
	case p == "oauth/access_token":
		reply(map[string]any{"access_token": "short-token", "user_id": fakeIGUser})
	case p == "access_token":
		reply(map[string]any{"access_token": "long-token", "expires_in": 5184000})
	case p == "refresh_access_token":
		reply(map[string]any{"access_token": "long-token-2", "expires_in": 5184000})
	case p == fakeVersion+"/me":
		reply(map[string]any{"user_id": fakeIGUser, "username": "demo_shop", "profile_picture_url": "http://127.0.0.1:9/p.jpg"})
	case strings.HasSuffix(p, "/subscribed_apps"):
		if r.Method == http.MethodPost {
			reply(map[string]any{"success": true})
		} else {
			reply(map[string]any{"data": []any{map[string]any{"id": "app"}}})
		}
	case strings.HasSuffix(p, "/media"):
		reply(map[string]any{"data": []any{map[string]any{"id": "R1", "caption": "Reel one", "media_type": "VIDEO",
			"media_product_type": "REELS", "timestamp": "2026-12-01T09:00:00+0000"}}})
	case strings.HasSuffix(p, "/comments"), strings.HasSuffix(p, "/conversations"):
		reply(map[string]any{"data": []any{}})
	case strings.HasSuffix(p, "/messages"):
		reply(map[string]any{"recipient_id": fakeFan, "message_id": f.id("mid")})
	case strings.HasSuffix(p, "/replies"):
		reply(map[string]any{"id": f.id("reply")})
	case r.Method == http.MethodGet && strings.Count(p, "/") == 1: // follow check on a user
		reply(map[string]any{"is_user_follow_business": true})
	default:
		http.NotFound(w, r)
	}
}

// guardDials makes every dial in this process, the app's Graph client and
// the test's browser alike, fail unless it goes to 127.0.0.1. The Graph
// client uses http.DefaultTransport.
func guardDials(t *testing.T) *[]string {
	t.Helper()
	var mu sync.Mutex
	bad := []string{}
	tr := http.DefaultTransport.(*http.Transport)
	orig := tr.DialContext
	d := &net.Dialer{Timeout: 5 * time.Second}
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, _ := net.SplitHostPort(addr)
		if host != "127.0.0.1" {
			mu.Lock()
			bad = append(bad, addr)
			mu.Unlock()
			return nil, fmt.Errorf("e2e: dial to %s refused: only 127.0.0.1 is allowed", addr)
		}
		return d.DialContext(ctx, network, addr)
	}
	tr.CloseIdleConnections()
	t.Cleanup(func() {
		tr.DialContext = orig
		mu.Lock()
		defer mu.Unlock()
		if len(bad) > 0 {
			t.Errorf("dialed hosts other than 127.0.0.1: %v", bad)
		}
	})
	return &bad
}

// eventually polls cond every 50 ms for up to d.
func eventually(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out after %v waiting for %s", d, what)
}

// TestEndToEnd drives the real `mc run` wiring against a fake Instagram: it
// sets a password, signs in, connects an account, builds and publishes a
// workflow, delivers a signed comment and a signed button tap, and reads the
// finished run back from the API.
func TestEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end test skipped with -short")
	}
	ctx, cancel := context.WithCancel(context.Background())
	pool := storetest.MigratedDB(t)
	guardDials(t)
	fake := newFakeIG(t)

	// private_reply start = ceiling (PF2); an idle bucket releases its first
	// run at once.
	limitsFile := filepath.Join(t.TempDir(), "limits.yaml")
	if err := os.WriteFile(limitsFile, []byte("send_api:\n  per_second: 100\nprivate_reply:\n  start_per_hour: 750\n  ceiling_per_hour: 750\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	publicLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	adminLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	adminURL := "http://" + adminLn.Addr().String()
	publicURL := "http://" + publicLn.Addr().String()
	cfg, err := loadConfig(env(map[string]string{
		"DATABASE_URL":     pool.Config().ConnString(),
		"MC_APP_SECRET":    "e2e-app-secret",
		"MC_VERIFY_TOKEN":  "e2e-verify",
		"MC_TOKEN_KEY":     testTokenKey,
		"MC_APP_ID":        "e2e-app-id",
		"MC_PUBLIC_URL":    publicURL,
		"MC_ADMIN_URL":     adminURL,
		"MC_LIMITS_FILE":   limitsFile,
		"MC_GRAPH_BASE":    fake.srv.URL,
		"MC_GRAPH_VERSION": fakeVersion,
		"MC_IG_OAUTH_URL":  fake.srv.URL + "/authorize",
		"MC_IG_TOKEN_URL":  fake.srv.URL + "/oauth/access_token",
		"MC_DB_MAX_CONNS":  "10",
		"MC_STEP_WORKERS":  "5",
	}))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- runWith(ctx, cfg, publicLn, adminLn, runOpts{}) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("runWith: %v", err)
			}
		case <-time.After(60 * time.Second):
			t.Error("runWith did not stop")
		}
	})

	// 1. admin set-password
	const email, password = "owner@example.com", "a long e2e password"
	if err := admin(ctx, pool, []string{"set-password", "--email", email}, strings.NewReader(password+"\n")); err != nil {
		t.Fatal(err)
	}

	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	adminReq := func(method, path, ctype, body, csrf string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, adminURL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		resp, err := browser.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
	eventually(t, 10*time.Second, "the admin listener to answer /healthz", func() bool {
		code, _ := adminReq("GET", "/healthz", "", "", "")
		return code == http.StatusOK
	})

	// 2. login: read the form's CSRF token, post the credentials.
	code, page := adminReq("GET", "/login", "", "", "")
	m := regexp.MustCompile(`name="csrf" value="([0-9a-f]+)"`).FindSubmatch(page)
	if code != http.StatusOK || m == nil {
		t.Fatalf("GET /login = %d, no csrf field", code)
	}
	form := url.Values{"csrf": {string(m[1])}, "email": {email}, "password": {password}}.Encode()
	if code, body := adminReq("POST", "/auth/login", "application/x-www-form-urlencoded", form, ""); code != http.StatusOK {
		t.Fatalf("login = %d %.200s", code, body)
	}
	var csrf string
	if err := pool.QueryRow(ctx, `SELECT csrf FROM sessions LIMIT 1`).Scan(&csrf); err != nil {
		t.Fatalf("no session after login: %v", err)
	}
	api := func(method, path, body string) (int, []byte) {
		return adminReq(method, path, "application/json", body, csrf)
	}

	// 3. connect: start -> fake authorize -> callback -> /.
	if code, body := adminReq("GET", "/auth/instagram/start", "", "", ""); code != http.StatusOK {
		t.Fatalf("connect = %d %.300s", code, body)
	}
	var accounts []struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
		Status   string `json:"status"`
	}
	_, body := api("GET", "/api/accounts", "")
	if err := json.Unmarshal(body, &accounts); err != nil || len(accounts) != 1 || accounts[0].Status != "active" || accounts[0].Username != "demo_shop" {
		t.Fatalf("accounts = %s (%v), want one active demo_shop", body, err)
	}
	acct := accounts[0].ID

	// 4. create a workflow on reel R1: greeting -> link, keyword LINK.
	code, body = api("POST", "/api/workflows", fmt.Sprintf(`{"account_id":%d,"media_id":"R1"}`, acct))
	var created struct{ ID int64 }
	if code != http.StatusCreated || json.Unmarshal(body, &created) != nil {
		t.Fatalf("create workflow = %d %s", code, body)
	}
	wf := created.ID
	const linkURL = "https://shop.example/e2e-link"
	draft := `{"draft_steps":[
		{"kind":"greeting","config":{"text":"Thanks for commenting!","button_title":"Send me the link"}},
		{"kind":"link","config":{"text":"Here you go","url":"` + linkURL + `"}}],
		"keywords":["LINK"],"dm_keyword":""}`
	if code, body := api("PUT", fmt.Sprintf("/api/workflows/%d", wf), draft); code != http.StatusOK {
		t.Fatalf("save draft = %d %s", code, body)
	}
	// 5. publish
	if code, body := api("POST", fmt.Sprintf("/api/workflows/%d/publish", wf), ""); code != http.StatusOK {
		t.Fatalf("publish = %d %s", code, body)
	}

	// 6. a signed comment webhook "LINK" from the fan.
	signedPost := func(payload any) {
		t.Helper()
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequestWithContext(ctx, "POST", publicURL+"/webhook", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Hub-Signature-256", ingest.Sign([]byte(cfg.AppSecret), b))
		resp, err := browser.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("webhook = %d", resp.StatusCode)
		}
	}
	now := time.Now()
	signedPost(map[string]any{"object": "instagram", "entry": []any{map[string]any{
		"id": fakeIGUser, "time": now.Unix(),
		"changes": []any{map[string]any{"field": "comments", "value": map[string]any{
			"id": "c_e2e_1", "text": "LINK", "from": map[string]any{"id": fakeFan, "username": "fan_one"},
			"media": map[string]any{"id": "R1"}}}}}}})

	// 7. the fake records a private reply to that comment with a button
	// whose payload is r:<id>:greeting.
	type sent struct {
		Recipient struct {
			ID        string `json:"id"`
			CommentID string `json:"comment_id"`
		} `json:"recipient"`
		Message struct {
			Text       string `json:"text"`
			Attachment struct {
				Payload struct {
					Buttons []struct {
						Payload string `json:"payload"`
						Title   string `json:"title"`
					} `json:"buttons"`
				} `json:"payload"`
			} `json:"attachment"`
		} `json:"message"`
	}
	messages := func() (out []sent) {
		for _, c := range fake.snapshot() {
			if c.Method == "POST" && strings.HasSuffix(c.Path, "/messages") {
				var s sent
				if json.Unmarshal(c.Body, &s) == nil {
					out = append(out, s)
				}
			}
		}
		return
	}
	var payload string
	greetingPayload := regexp.MustCompile(`^r:\d+:greeting$`)
	eventually(t, 10*time.Second, "the private reply with the greeting button", func() bool {
		for _, s := range messages() {
			if s.Recipient.CommentID == "c_e2e_1" && len(s.Message.Attachment.Payload.Buttons) == 1 &&
				greetingPayload.MatchString(s.Message.Attachment.Payload.Buttons[0].Payload) {
				payload = s.Message.Attachment.Payload.Buttons[0].Payload
				return true
			}
		}
		return false
	})

	// 8. a signed postback webhook with that payload.
	signedPost(map[string]any{"object": "instagram", "entry": []any{map[string]any{
		"id": fakeIGUser, "time": time.Now().Unix(),
		"messaging": []any{map[string]any{
			"sender": map[string]any{"id": fakeFan}, "recipient": map[string]any{"id": fakeIGUser},
			"timestamp": time.Now().UnixMilli(),
			"postback":  map[string]any{"mid": "mid_tap_1", "payload": payload, "title": "Send me the link"}}}}}})

	// 9. the fake records a DM to the fan with the link.
	eventually(t, 10*time.Second, "the DM with the link", func() bool {
		for _, s := range messages() {
			if s.Recipient.ID == fakeFan && strings.Contains(string(mustJSON(s)), linkURL) {
				return true
			}
		}
		return false
	})

	// 10. the ledger shows the run Done, greeting and link sent.
	var runs []struct {
		State string `json:"state"`
		Steps []struct {
			Step  string `json:"step"`
			State string `json:"state"`
		} `json:"steps"`
	}
	eventually(t, 10*time.Second, "the run to be Done", func() bool {
		_, body := api("GET", fmt.Sprintf("/api/runs?workflow=%d", wf), "")
		runs = nil
		return json.Unmarshal(body, &runs) == nil && len(runs) == 1 && runs[0].State == "Done"
	})
	got := map[string]string{}
	for _, s := range runs[0].Steps {
		got[s.Step] = s.State
	}
	if got["greeting"] != "sent" || got["link"] != "sent" {
		t.Fatalf("steps = %v, want greeting and link sent", got)
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }
