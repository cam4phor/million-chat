package scenario

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/million-chat/mc/internal/web"
)

// deleteViaHTTP posts Meta's signed data-deletion request for user to the
// public listener and requires a 200.
func (w *World) deleteViaHTTP(user string) {
	w.T.Helper()
	p, _ := json.Marshal(map[string]any{"algorithm": "HMAC-SHA256", "user_id": user, "issued_at": 1796000000})
	pp := base64.RawURLEncoding.EncodeToString(p)
	m := hmac.New(sha256.New, w.AppSecret)
	m.Write([]byte(pp))
	sr := base64.RawURLEncoding.EncodeToString(m.Sum(nil)) + "." + pp
	h := web.PublicHandler(web.Deps{Pool: w.Pool, Clock: w.Clock, Cfg: web.Config{
		AppSecret: string(w.AppSecret), VerifyToken: w.VerifyToken, PublicURL: "https://public.example",
	}})
	r := httptest.NewRequest(http.MethodPost, "/meta/delete", strings.NewReader(url.Values{"signed_request": {sr}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		w.T.Fatalf("scenario: /meta/delete answered %d: %s", rec.Code, rec.Body)
	}
}

func (w *World) countFor(user string) (contacts, comments, runs, ledger int) {
	w.T.Helper()
	if err := w.Pool.QueryRow(w.Ctx, `SELECT
		(SELECT count(*) FROM contacts WHERE ig_user_id = $1),
		(SELECT count(*) FROM comments WHERE payload->'from'->>'id' = $1),
		(SELECT count(*) FROM runs r JOIN contacts c ON c.id = r.contact_id WHERE c.ig_user_id = $1),
		(SELECT count(*) FROM run_steps s JOIN runs r ON r.id = s.run_id JOIN contacts c ON c.id = r.contact_id WHERE c.ig_user_id = $1)`,
		user).Scan(&contacts, &comments, &runs, &ledger); err != nil {
		w.T.Fatalf("scenario: countFor: %v", err)
	}
	return
}

// TestDelete_Contact: the person's contact, comments, runs and ledger rows
// are gone in every account; others' stay.
func TestDelete_Contact(t *testing.T) {
	w := New(t)
	a, b := w.Account("acct-a"), w.Account("acct-b")
	_, ma := w.Reel(a, ReelOpts{})
	_, mb := w.Reel(b, ReelOpts{})
	w.Comment(a, ma, "7001", "link")
	w.Comment(b, mb, "7001", "link")
	w.Comment(a, ma, "7002", "link")
	w.Tick() // greetings sent: ledger rows exist
	if c, m, r, l := w.countFor("7001"); c != 2 || m != 2 || r != 2 || l == 0 {
		t.Fatalf("before: contacts=%d comments=%d runs=%d ledger=%d", c, m, r, l)
	}

	w.deleteViaHTTP("7001")
	if c, m, r, l := w.countFor("7001"); c+m+r+l != 0 {
		t.Fatalf("after: contacts=%d comments=%d runs=%d ledger=%d, want all 0", c, m, r, l)
	}
	if c, m, r, _ := w.countFor("7002"); c != 1 || m != 1 || r != 1 {
		t.Fatalf("bob: contacts=%d comments=%d runs=%d, want 1 each", c, m, r)
	}
}

// TestDelete_ThenQueuedRun: S30 through the HTTP path. A run queued for the
// person is gone, and no Meta call is made for them afterwards.
func TestDelete_ThenQueuedRun(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	_, media := w.Reel(acct, ReelOpts{})
	w.Comment(acct, media, "7001", "link")
	w.Comment(acct, media, "7002", "link")

	w.deleteViaHTTP("7001")
	w.Tick()
	for _, c := range w.Meta.Calls() {
		if c.IGUserID == "7001" {
			t.Fatalf("Meta call for ann after deletion: %+v", c)
		}
	}
	if c, m, r, l := w.countFor("7001"); c+m+r+l != 0 {
		t.Fatalf("ann left rows: %d %d %d %d", c, m, r, l)
	}
	if w.RunCount() != 1 {
		t.Fatalf("runs = %d, want bob's 1", w.RunCount())
	}
}
