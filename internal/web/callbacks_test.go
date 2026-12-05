package web_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/secret"
	"github.com/million-chat/mc/internal/store"
	"github.com/million-chat/mc/internal/store/storetest"
	"github.com/million-chat/mc/internal/web"
)

var cbSecret = []byte("app-secret")

// signedRequest builds Meta's signed_request: base64url(sig) "." base64url(payload).
func signedRequest(secret []byte, payload map[string]any) string {
	p, _ := json.Marshal(payload)
	pp := base64.RawURLEncoding.EncodeToString(p)
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(pp))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil)) + "." + pp
}

func validPayload(uid string) map[string]any {
	return map[string]any{"algorithm": "HMAC-SHA256", "user_id": uid, "issued_at": 1796000000}
}

func TestSignedRequest(t *testing.T) {
	good := signedRequest(cbSecret, validPayload("1001"))
	got, err := web.ParseSignedRequest(good, cbSecret)
	if err != nil || got["user_id"] != "1001" {
		t.Fatalf("valid: %v, %v", got, err)
	}
	// padded base64url is accepted too
	parts := strings.SplitN(good, ".", 2)
	pl, _ := base64.RawURLEncoding.DecodeString(parts[1])
	pp := base64.URLEncoding.EncodeToString(pl) // the HMAC covers the part as sent
	m := hmac.New(sha256.New, cbSecret)
	m.Write([]byte(pp))
	padded := base64.URLEncoding.EncodeToString(m.Sum(nil)) + "." + pp
	if _, err := web.ParseSignedRequest(padded, cbSecret); err != nil {
		t.Errorf("padded: %v", err)
	}
	badAlg := validPayload("1001")
	badAlg["algorithm"] = "HMAC-SHA1"
	for name, sr := range map[string]string{
		"wrong signature": signedRequest([]byte("other"), validPayload("1001")),
		"wrong algorithm": signedRequest(cbSecret, badAlg),
		"bad base64":      "!!!." + parts[1],
		"missing dot":     strings.ReplaceAll(good, ".", ""),
		"empty":           "",
		"not json": func() string {
			pp := base64.RawURLEncoding.EncodeToString([]byte("nope"))
			m := hmac.New(sha256.New, cbSecret)
			m.Write([]byte(pp))
			return base64.RawURLEncoding.EncodeToString(m.Sum(nil)) + "." + pp
		}(),
	} {
		if _, err := web.ParseSignedRequest(sr, cbSecret); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

type cbEnv struct {
	*env
	pub http.Handler
}

func newCBEnv(t *testing.T) *cbEnv {
	t.Helper()
	pool := storetest.MigratedDB(t)
	clk := clock.NewFake(t0)
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := web.SetPassword(context.Background(), pool, testEmail, testPassword); err != nil {
		t.Fatal(err)
	}
	d := web.Deps{Pool: pool, Clock: clk, Box: box, Cfg: web.Config{
		AppSecret: string(cbSecret), VerifyToken: "v", AdminURL: "http://localhost:8081", PublicURL: "https://public.example",
	}}
	return &cbEnv{env: &env{pool: pool, clk: clk, admin: web.AdminHandler(d)}, pub: web.PublicHandler(d)}
}

func (e *cbEnv) post(path, sr string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(url.Values{"signed_request": {sr}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	e.pub.ServeHTTP(rec, r)
	return rec
}

// account seeds a connected account with buckets and one active workflow.
func (e *cbEnv) account(t *testing.T, igUser string) (acct, wf int64) {
	t.Helper()
	ctx := context.Background()
	var ws int64
	if err := e.pool.QueryRow(ctx, `SELECT id FROM workspaces ORDER BY id LIMIT 1`).Scan(&ws); err != nil {
		t.Fatal(err)
	}
	if err := e.pool.QueryRow(ctx, `INSERT INTO ig_accounts (workspace_id, ig_user_id, token_enc, status) VALUES ($1, $2, '\x01', 'active') RETURNING id`, ws, igUser).Scan(&acct); err != nil {
		t.Fatal(err)
	}
	if err := store.InTx(ctx, e.pool, func(tx pgx.Tx) error { return store.CreateBuckets(ctx, tx, acct, t0) }); err != nil {
		t.Fatal(err)
	}
	if err := e.pool.QueryRow(ctx, `INSERT INTO workflows (ig_account_id, media_id, status) VALUES ($1, 'm1', 'active') RETURNING id`, acct).Scan(&wf); err != nil {
		t.Fatal(err)
	}
	return acct, wf
}

func TestDeauth(t *testing.T) {
	e := newCBEnv(t)
	ctx := context.Background()
	acct, wf := e.account(t, "90000000000000001")

	// bad requests change nothing
	for _, sr := range []string{"", "garbage", signedRequest([]byte("x"), validPayload("90000000000000001"))} {
		rec := e.post("/meta/deauth", sr)
		if rec.Code != http.StatusBadRequest || (sr != "" && strings.Contains(rec.Body.String(), sr)) {
			t.Errorf("bad %q = %d %q", sr, rec.Code, rec.Body)
		}
	}
	var status string
	var hasToken bool
	read := func() {
		if err := e.pool.QueryRow(ctx, `SELECT status, token_enc IS NOT NULL FROM ig_accounts WHERE id = $1`, acct).Scan(&status, &hasToken); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if status != "active" || !hasToken {
		t.Fatalf("bad requests changed the account: %s %v", status, hasToken)
	}

	// unknown user: 200, no change
	if rec := e.post("/meta/deauth", signedRequest(cbSecret, validPayload("5"))); rec.Code != http.StatusOK {
		t.Fatalf("unknown user = %d", rec.Code)
	}
	read()
	if status != "active" || !hasToken {
		t.Fatalf("unknown user changed the account: %s %v", status, hasToken)
	}

	// the owner deauthorizes (twice: idempotent)
	for i := 0; i < 2; i++ {
		if rec := e.post("/meta/deauth", signedRequest(cbSecret, validPayload("90000000000000001"))); rec.Code != http.StatusOK {
			t.Fatalf("deauth = %d %s", rec.Code, rec.Body)
		}
	}
	read()
	if status != "deauthorized" || hasToken {
		t.Fatalf("after deauth: %s token=%v", status, hasToken)
	}
	var paused bool
	if err := e.pool.QueryRow(ctx, `SELECT paused_until = $2 FROM rate_buckets WHERE ig_account_id = $1 AND limit_kind = 'all'`,
		acct, t0.Add(store.AccountPauseUntilReconnect)).Scan(&paused); err != nil || !paused {
		t.Fatalf("all bucket paused until reconnect: %v, %v", paused, err)
	}
	var wfStatus string
	if err := e.pool.QueryRow(ctx, `SELECT status FROM workflows WHERE id = $1`, wf).Scan(&wfStatus); err != nil || wfStatus != "unpublished" {
		t.Fatalf("workflow = %q, %v", wfStatus, err)
	}
}

var codeRE = regexp.MustCompile(`^[0-9a-f]{16}$`)

func TestDelete_Callback(t *testing.T) {
	e := newCBEnv(t)
	ctx := context.Background()
	acct, _ := e.account(t, "90000000000000001")

	if rec := e.post("/meta/delete", "bad"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad = %d", rec.Code)
	}
	if n := e.count(t, `SELECT count(*) FROM deletion_requests`); n != 0 {
		t.Fatalf("bad request stored %d rows", n)
	}

	rec := e.post("/meta/delete", signedRequest(cbSecret, validPayload("90000000000000001")))
	if rec.Code != http.StatusOK {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body)
	}
	var out struct{ URL, ConfirmationCode string }
	var raw map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	out.URL, out.ConfirmationCode = raw["url"], raw["confirmation_code"]
	if !codeRE.MatchString(out.ConfirmationCode) || out.URL != "https://public.example/meta/delete/status/"+out.ConfirmationCode {
		t.Fatalf("response = %v", raw)
	}
	var status string
	var hasToken bool
	if err := e.pool.QueryRow(ctx, `SELECT status, token_enc IS NOT NULL FROM ig_accounts WHERE id = $1`, acct).Scan(&status, &hasToken); err != nil || status != "deauthorized" || hasToken {
		t.Fatalf("owner account: %s %v %v", status, hasToken, err)
	}
	var st, uid string
	if err := e.pool.QueryRow(ctx, `SELECT status, ig_user_id FROM deletion_requests WHERE code = $1`, out.ConfirmationCode).Scan(&st, &uid); err != nil || st != "done" || uid != "90000000000000001" {
		t.Fatalf("deletion_requests: %s %s %v", st, uid, err)
	}

	// status page
	get := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRecorder()
		e.pub.ServeHTTP(r, httptest.NewRequest(http.MethodGet, path, nil))
		return r
	}
	page := get("/meta/delete/status/" + out.ConfirmationCode)
	want := "Deletion request " + out.ConfirmationCode + ": completed on 2026-12-07"
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), want) {
		t.Fatalf("status page = %d %q, want %q", page.Code, page.Body, want)
	}
	for _, p := range []string{"/meta/delete/status/0123456789abcdef", "/meta/delete/status/XYZ", "/meta/delete/status/0123456789ABCDEF", "/meta/delete/status/" + out.ConfirmationCode + "0"} {
		if rec := get(p); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, rec.Code)
		}
	}

	// an unknown user still gets a code (nothing to delete)
	rec = e.post("/meta/delete", signedRequest(cbSecret, validPayload("6")))
	if rec.Code != http.StatusOK || e.count(t, `SELECT count(*) FROM deletion_requests`) != 2 {
		t.Fatalf("stranger = %d", rec.Code)
	}
}

// The admin listener does not serve the callbacks: they need a session there.
func TestMetaRoutes_NotOnAdminListener(t *testing.T) {
	e := newCBEnv(t)
	for _, path := range []string{"/meta/deauth", "/meta/delete"} {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(url.Values{"signed_request": {signedRequest(cbSecret, validPayload("7"))}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if rec := e.do(r); rec.Code == http.StatusOK {
			t.Errorf("admin POST %s = 200", path)
		}
	}
	if n := e.count(t, `SELECT count(*) FROM deletion_requests`); n != 0 {
		t.Errorf("admin listener stored %d deletion requests", n)
	}
}

// Instagram ids above 2^53 must survive the JSON round trip exactly.
func TestDelete_BigNumericID(t *testing.T) {
	e := newCBEnv(t)
	ctx := context.Background()
	acct, _ := e.account(t, "90000000000000001")
	const target, neighbour = "17841400000000123", "17841400000000124" // > 2^53; float64 maps both to one value
	for _, u := range []string{target, neighbour} {
		if _, err := e.pool.Exec(ctx, `INSERT INTO contacts (ig_account_id, ig_user_id) VALUES ($1, $2)`, acct, u); err != nil {
			t.Fatal(err)
		}
	}
	// numeric (not string) user_id in the payload
	p, _ := json.Marshal(map[string]any{"algorithm": "HMAC-SHA256", "issued_at": 1})
	body := strings.Replace(string(p), "{", `{"user_id":`+target+",", 1)
	pp := base64.RawURLEncoding.EncodeToString([]byte(body))
	m := hmac.New(sha256.New, cbSecret)
	m.Write([]byte(pp))
	sr := base64.RawURLEncoding.EncodeToString(m.Sum(nil)) + "." + pp
	if rec := e.post("/meta/delete", sr); rec.Code != http.StatusOK {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body)
	}
	if n := e.count(t, `SELECT count(*) FROM contacts WHERE ig_user_id = $1`, target); n != 0 {
		t.Errorf("target contact left: %d", n)
	}
	if n := e.count(t, `SELECT count(*) FROM contacts WHERE ig_user_id = $1`, neighbour); n != 1 {
		t.Errorf("neighbour contact = %d, want 1", n)
	}
	var uid string
	if err := e.pool.QueryRow(ctx, `SELECT ig_user_id FROM deletion_requests`).Scan(&uid); err != nil || uid != target {
		t.Errorf("deletion_requests id = %q, %v", uid, err)
	}
}

func TestMetaUserID_Invalid(t *testing.T) {
	e := newCBEnv(t)
	for _, uid := range []any{"ann", "12a", "", "-5", "1.5", 1.5, true, nil, []string{"1"}} {
		for _, path := range []string{"/meta/deauth", "/meta/delete"} {
			if rec := e.post(path, signedRequest(cbSecret, validPayload2(uid))); rec.Code != http.StatusBadRequest {
				t.Errorf("%s user_id %v = %d, want 400", path, uid, rec.Code)
			}
		}
	}
	if n := e.count(t, `SELECT count(*) FROM deletion_requests`); n != 0 {
		t.Errorf("stored %d requests", n)
	}
}

func validPayload2(uid any) map[string]any {
	return map[string]any{"algorithm": "HMAC-SHA256", "user_id": uid, "issued_at": 1}
}
