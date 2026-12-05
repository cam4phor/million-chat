package ingest_test

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/million-chat/mc/internal/ingest"
	"github.com/million-chat/mc/internal/scenario"
)

func post(w *scenario.World, body string, sig string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewBufferString(body))
	req.Header.Set("X-Hub-Signature-256", sig)
	rec := httptest.NewRecorder()
	w.Handler.ServeHTTP(rec, req)
	return rec
}

func count(t *testing.T, w *scenario.World, q string) int {
	t.Helper()
	var n int
	if err := w.Pool.QueryRow(w.Ctx, q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func commentBody(acct string, ids ...string) string {
	var entries []string
	for _, id := range ids {
		entries = append(entries, fmt.Sprintf(
			`{"id":%q,"time":1700000000,"changes":[{"field":"comments","value":{"id":%q,"text":"link","from":{"id":"ann","username":"ann"},"media":{"id":"m1"}}}]}`, acct, id))
	}
	return `{"object":"instagram","entry":[` + strings.Join(entries, ",") + `]}`
}

func TestWebhook_BadSignature401(t *testing.T) {
	w := scenario.New(t)
	w.Account("creator")
	body := commentBody("creator", "c1")
	if rec := post(w, body, "sha256=deadbeef"); rec.Code != 401 {
		t.Fatalf("code = %d, want 401", rec.Code)
	}
	if rec := post(w, body, ""); rec.Code != 401 {
		t.Fatalf("no signature: code = %d, want 401", rec.Code)
	}
	if n := count(t, w, `SELECT count(*) FROM comments`) + count(t, w, `SELECT count(*) FROM river_job`) + count(t, w, `SELECT count(*) FROM dead_letters`); n != 0 {
		t.Fatalf("stored %d rows after a bad signature, want 0", n)
	}
}

func TestWebhook_VerifyChallenge(t *testing.T) {
	w := scenario.New(t)
	url := "/webhook?hub.mode=subscribe&hub.verify_token=" + w.VerifyToken + "&hub.challenge=12345"
	rec := httptest.NewRecorder()
	w.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, url, nil))
	if rec.Code != 200 || rec.Body.String() != "12345" {
		t.Fatalf("got %d %q, want 200 12345", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	w.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/webhook?hub.mode=subscribe&hub.verify_token=wrong&hub.challenge=1", nil))
	if rec.Code != 403 {
		t.Fatalf("wrong token: code = %d, want 403", rec.Code)
	}
}

func TestWebhook_CommentStoredOnceAndRouteJobQueued(t *testing.T) {
	w := scenario.New(t)
	w.Account("creator")
	body := commentBody("creator", "c1")
	for i := 0; i < 2; i++ {
		if rec := post(w, body, w.Sign(body)); rec.Code != 200 {
			t.Fatalf("post %d: code = %d", i, rec.Code)
		}
	}
	if n := count(t, w, `SELECT count(*) FROM comments WHERE comment_id = 'c1' AND media_id = 'm1' AND commented_at = to_timestamp(1700000000)`); n != 1 {
		t.Fatalf("comments = %d, want 1", n)
	}
	if n := count(t, w, `SELECT count(*) FROM river_job WHERE kind = 'route' AND queue = 'route'`); n != 1 {
		t.Fatalf("route jobs = %d, want 1", n)
	}
}

// Review item 8: a reply inside a comment thread (parent_id set) never starts
// a flow, as the live script already does; only top-level comments do.
func TestWebhook_ThreadReplyIgnored(t *testing.T) {
	w := scenario.New(t)
	w.Account("creator")
	body := `{"object":"instagram","entry":[{"id":"creator","time":1700000000,"changes":[{"field":"comments","value":` +
		`{"id":"c2","parent_id":"c1","text":"link","from":{"id":"ann","username":"ann"},"media":{"id":"m1"}}}]}]}`
	if rec := post(w, body, w.Sign(body)); rec.Code != 200 {
		t.Fatalf("code = %d, want 200", rec.Code)
	}
	if n := count(t, w, `SELECT count(*) FROM comments`); n != 0 {
		t.Fatalf("comments = %d, want 0", n)
	}
	if n := count(t, w, `SELECT count(*) FROM river_job WHERE kind = 'route'`); n != 0 {
		t.Fatalf("route jobs = %d, want 0", n)
	}
}

func TestWebhook_BadEntryDoesNotFailBatch(t *testing.T) {
	w := scenario.New(t)
	w.Account("creator")
	var entries []string
	for i := 0; i < 50; i++ {
		if i == 16 { // entry 17
			entries = append(entries, `{"id":"creator","time":1700000000,"changes":[{"field":"comments","value":{"text":"no id"}}]}`)
			continue
		}
		entries = append(entries, strings.TrimSuffix(strings.TrimPrefix(commentBody("creator", fmt.Sprintf("c%d", i)), `{"object":"instagram","entry":[`), `]}`))
	}
	body := `{"object":"instagram","entry":[` + strings.Join(entries, ",") + `]}`
	if rec := post(w, body, w.Sign(body)); rec.Code != 200 {
		t.Fatalf("code = %d, want 200", rec.Code)
	}
	if n := count(t, w, `SELECT count(*) FROM comments`); n != 49 {
		t.Fatalf("comments = %d, want 49", n)
	}
	if n := count(t, w, `SELECT count(*) FROM dead_letters WHERE error <> '' AND payload->>'id' = 'creator'`); n != 1 {
		t.Fatalf("dead_letters = %d, want 1", n)
	}
	if n := count(t, w, `SELECT count(*) FROM river_job WHERE kind = 'route'`); n != 49 {
		t.Fatalf("route jobs = %d, want 49", n)
	}
}

func TestWebhook_DBDown503(t *testing.T) {
	w := scenario.New(t)
	w.Account("creator")
	body := commentBody("creator", "c1")
	w.Pool.Close()
	if rec := post(w, body, w.Sign(body)); rec.Code != 503 {
		t.Fatalf("code = %d, want 503", rec.Code)
	}
}

// A deployment with an unset app secret must not accept payloads signed with
// the empty key.
func TestWebhook_EmptySecretRejects(t *testing.T) {
	w := scenario.New(t)
	w.Account("creator")
	w.Handler = ingest.NewHandler(ingest.Config{}, w.Pool, w.Clock, w.River)
	body := commentBody("creator", "c1")
	if rec := post(w, body, ingest.Sign(nil, []byte(body))); rec.Code != 401 {
		t.Fatalf("code = %d, want 401", rec.Code)
	}
	if n := count(t, w, `SELECT count(*) FROM comments`) + count(t, w, `SELECT count(*) FROM river_job`); n != 0 {
		t.Fatalf("stored %d rows, want 0", n)
	}
}

func messagingBody(acct, item string) string {
	return fmt.Sprintf(`{"object":"instagram","entry":[{"id":%q,"time":1700000000,"messaging":[%s]}]}`, acct, item)
}

// A tap or a DM delivered twice with the same mid is stored once and routed once.
func TestWebhook_MessageDedupByMid(t *testing.T) {
	for name, item := range map[string]string{
		"tap": `{"sender":{"id":"ann"},"recipient":{"id":"creator"},"timestamp":1700000000000,"postback":{"mid":"m-1","payload":"r:1:greeting","title":"Get it"}}`,
		"dm":  `{"sender":{"id":"ann"},"recipient":{"id":"creator"},"timestamp":1700000000000,"message":{"mid":"m-1","text":"LINK"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			w := scenario.New(t)
			w.Account("creator")
			body := messagingBody("creator", item)
			for i := 0; i < 2; i++ {
				if rec := post(w, body, w.Sign(body)); rec.Code != 200 {
					t.Fatalf("post %d: code = %d", i, rec.Code)
				}
			}
			if n := count(t, w, `SELECT count(*) FROM message_dedup WHERE mid = 'm-1'`); n != 1 {
				t.Fatalf("message_dedup = %d, want 1", n)
			}
			if n := count(t, w, `SELECT count(*) FROM river_job WHERE kind = 'route' AND args->>'source' = 'message'`); n != 1 {
				t.Fatalf("route jobs = %d, want 1", n)
			}
		})
	}
}

// A tap delivered on the standby channel (another app holds the
// conversation) is stored and routed like one on the messaging channel.
func TestWebhook_StandbyTapRouted(t *testing.T) {
	w := scenario.New(t)
	w.Account("creator")
	item := `{"sender":{"id":"ann"},"recipient":{"id":"creator"},"timestamp":1700000000000,"postback":{"mid":"m-s","payload":"r:1:greeting","title":"Get it"}}`
	body := fmt.Sprintf(`{"object":"instagram","entry":[{"id":"creator","time":1700000000,"standby":[%s]}]}`, item)
	if rec := post(w, body, w.Sign(body)); rec.Code != 200 {
		t.Fatalf("code = %d", rec.Code)
	}
	if n := count(t, w, `SELECT count(*) FROM river_job WHERE kind = 'route' AND args->>'source' = 'message'`); n != 1 {
		t.Fatalf("route jobs = %d, want 1", n)
	}
}
