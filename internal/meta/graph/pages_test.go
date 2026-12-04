package graph

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/store"
)

const (
	testPageID    = "PAGE1"
	testPageToken = "EAA-page-secret"
)

// pageSrc is a TokenSource with a linked Page.
type pageSrc struct {
	mu      sync.Mutex
	pageErr error // returned by PageToken when set
	dropped int
}

func (*pageSrc) Token(context.Context, int64) (Cred, error) {
	return Cred{IGUserID: testIGID, Token: testToken}, nil
}

func (p *pageSrc) PageToken(context.Context, int64) (string, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pageErr != nil {
		return "", "", p.pageErr
	}
	if p.dropped > 0 {
		return "", "", store.ErrNoPageToken
	}
	return testPageID, testPageToken, nil
}

func (p *pageSrc) DropPageToken(context.Context, int64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dropped++
	return nil
}

type hit struct{ path, auth, body string }

// pageServer answers the Page messages path with pageResp and the Instagram
// messages path with a success, and records every request in order.
func pageServer(t *testing.T, pageResp func(w http.ResponseWriter)) (*Client, *pageSrc, *[]hit) {
	t.Helper()
	var mu sync.Mutex
	hits := &[]hit{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		*hits = append(*hits, hit{r.URL.Path, r.Header.Get("Authorization"), string(b)})
		mu.Unlock()
		switch r.URL.Path {
		case "/fb/v27.0/" + testPageID + "/messages":
			pageResp(w)
		case "/v27.0/" + testIGID + "/messages":
			w.Write([]byte(`{"recipient_id":"U1","message_id":"mid.ig"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	ps := &pageSrc{}
	c := New(Config{GraphBase: srv.URL, FBGraphBase: srv.URL + "/fb", Version: "v27.0", HTTP: srv.Client(),
		CallTimeout: 2 * time.Second}, ps, nil)
	return c, ps, hits
}

func graphErr(w http.ResponseWriter, status int, body string) {
	w.WriteHeader(status)
	w.Write([]byte(body))
}

func TestPageSend_UsesPageToken(t *testing.T) {
	c, _, hits := pageServer(t, func(w http.ResponseWriter) { w.Write([]byte(`{"message_id":"mid.page"}`)) })
	res, err := c.SendDM(context.Background(), 1, "U1", meta.Message{Text: "hello"})
	if err != nil || res.MessageID != "mid.page" {
		t.Fatalf("SendDM = %+v, %v", res, err)
	}
	if len(*hits) != 1 {
		t.Fatalf("hits = %+v, want one Page call", *hits)
	}
	h := (*hits)[0]
	if h.auth != "Bearer "+testPageToken || h.body != `{"recipient":{"id":"U1"},"message":{"text":"hello"}}` {
		t.Fatalf("page call = %+v", h)
	}
}

func TestPageSend_PrivateReplyByComment(t *testing.T) {
	c, _, hits := pageServer(t, func(w http.ResponseWriter) { w.Write([]byte(`{"message_id":"mid.page"}`)) })
	if _, err := c.PrivateReply(context.Background(), 1, "C1", meta.Message{Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	if (*hits)[0].body != `{"recipient":{"comment_id":"C1"},"message":{"text":"hi"}}` {
		t.Fatalf("body = %s", (*hits)[0].body)
	}
}

func TestPageSend_FallsBackPerMessage(t *testing.T) {
	for name, body := range map[string]string{
		"code 230":        `{"error":{"code":230,"message":"consent"}}`,
		"subcode 2534001": `{"error":{"code":10,"error_subcode":2534001,"message":"refused"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			c, ps, hits := pageServer(t, func(w http.ResponseWriter) { graphErr(w, 400, body) })
			res, err := c.SendDM(context.Background(), 1, "U1", meta.Message{Text: "x"})
			if err != nil || res.MessageID != "mid.ig" {
				t.Fatalf("SendDM = %+v, %v; want the Instagram send", res, err)
			}
			if len(*hits) != 2 || (*hits)[1].auth != "Bearer "+testToken {
				t.Fatalf("hits = %+v", *hits)
			}
			if ps.dropped != 0 {
				t.Fatal("a per-message refusal must keep the Page linked")
			}
		})
	}
}

func TestPageSend_RejectedTokenUnlinksPage(t *testing.T) {
	for name, body := range map[string]string{
		"expired token":      `{"error":{"code":190,"message":"expired"}}`,
		"missing permission": `{"error":{"code":10,"message":"no permission"}}`,
		"code 200":           `{"error":{"code":200,"message":"permissions error"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			c, ps, hits := pageServer(t, func(w http.ResponseWriter) { graphErr(w, 400, body) })
			res, err := c.SendDM(context.Background(), 1, "U1", meta.Message{Text: "x"})
			if err != nil || res.MessageID != "mid.ig" {
				t.Fatalf("SendDM = %+v, %v", res, err)
			}
			if ps.dropped != 1 {
				t.Fatalf("dropped = %d, want 1", ps.dropped)
			}
			// The next send skips the Page.
			if _, err := c.SendDM(context.Background(), 1, "U1", meta.Message{Text: "y"}); err != nil {
				t.Fatal(err)
			}
			if len(*hits) != 3 || !strings.HasPrefix((*hits)[2].path, "/v27.0/") {
				t.Fatalf("hits = %+v", *hits)
			}
		})
	}
}

func TestPageSend_OtherErrorsAreNotRetried(t *testing.T) {
	c, ps, hits := pageServer(t, func(w http.ResponseWriter) {
		graphErr(w, 400, `{"error":{"code":4,"message":"rate limit"}}`)
	})
	_, err := c.SendDM(context.Background(), 1, "U1", meta.Message{Text: "x"})
	var ge *meta.GraphError
	if !errors.As(err, &ge) || ge.Code != 4 {
		t.Fatalf("err = %v, want code 4", err)
	}
	if len(*hits) != 1 || ps.dropped != 0 {
		t.Fatalf("hits = %d, dropped = %d", len(*hits), ps.dropped)
	}
}

func TestPageSend_TimeoutIsNotRetried(t *testing.T) {
	c, _, hits := pageServer(t, func(w http.ResponseWriter) { time.Sleep(3 * time.Second) })
	_, err := c.SendDM(context.Background(), 1, "U1", meta.Message{Text: "x"})
	var ge *meta.GraphError
	if !errors.As(err, &ge) || ge.HTTPStatus != 0 {
		t.Fatalf("err = %v, want the uncertain timeout", err)
	}
	if len(*hits) != 1 {
		t.Fatalf("hits = %d: an uncertain send must not be sent again", len(*hits))
	}
}

func TestPageSend_NoPageOrLoadErrorUsesInstagram(t *testing.T) {
	for name, perr := range map[string]error{"no page": store.ErrNoPageToken, "db error": errors.New("db down")} {
		t.Run(name, func(t *testing.T) {
			c, ps, hits := pageServer(t, func(w http.ResponseWriter) { t.Fatal("page called") })
			ps.pageErr = perr
			res, err := c.SendDM(context.Background(), 1, "U1", meta.Message{Text: "x"})
			if err != nil || res.MessageID != "mid.ig" || len(*hits) != 1 {
				t.Fatalf("SendDM = %+v, %v, hits %d", res, err, len(*hits))
			}
		})
	}
}

func TestPublicReply_StaysOnInstagram(t *testing.T) {
	c, _, hits := pageServer(t, func(w http.ResponseWriter) { t.Fatal("page called") })
	// The replies edge answers 404 on this server; only the path matters.
	_, _ = c.PublicReply(context.Background(), 1, "C1", "thanks")
	if len(*hits) != 1 || (*hits)[0].path != "/v27.0/C1/replies" {
		t.Fatalf("hits = %+v", *hits)
	}
}

func TestPageAuthorizeURL(t *testing.T) {
	c := New(Config{AppID: "APP", FBOAuthURL: "https://fb.test/v27.0/dialog/oauth"}, tokSrc{}, nil)
	u, _ := url.Parse(c.PageAuthorizeURL("ST", "https://admin.test/auth/facebook/callback"))
	q := u.Query()
	if u.Host != "fb.test" || q.Get("client_id") != "APP" || q.Get("state") != "ST" ||
		q.Get("redirect_uri") != "https://admin.test/auth/facebook/callback" || q.Get("response_type") != "code" {
		t.Fatalf("url = %s", u)
	}
	if !strings.Contains(q.Get("scope"), "pages_show_list") || q.Get("config_id") != "" {
		t.Fatalf("scope = %q config_id = %q", q.Get("scope"), q.Get("config_id"))
	}
	c = New(Config{AppID: "APP", FBOAuthURL: "https://fb.test/x", FBConfigID: "CFG9"}, tokSrc{}, nil)
	u, _ = url.Parse(c.PageAuthorizeURL("ST", "r"))
	if u.Query().Get("config_id") != "CFG9" || u.Query().Get("scope") != "" {
		t.Fatalf("url = %s", u)
	}
}

func TestExchangePages(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		got = append(got, r.URL.Path)
		switch {
		case r.URL.Path == "/v27.0/oauth/access_token" && q.Get("code") == "CODE":
			if q.Get("client_secret") != "SEC" || q.Get("redirect_uri") != "https://cb" || q.Get("client_id") != "APP" {
				t.Errorf("code exchange query = %v", q)
			}
			w.Write([]byte(`{"access_token":"SHORT","token_type":"bearer"}`))
		case r.URL.Path == "/v27.0/oauth/access_token" && q.Get("grant_type") == "fb_exchange_token":
			if q.Get("fb_exchange_token") != "SHORT" || q.Get("client_secret") != "SEC" {
				t.Errorf("long exchange query = %v", q)
			}
			w.Write([]byte(`{"access_token":"LONG","expires_in":5184000}`))
		case r.URL.Path == "/v27.0/me/accounts":
			if r.Header.Get("Authorization") != "Bearer LONG" || strings.Contains(r.URL.RawQuery, "LONG") {
				t.Errorf("pages call auth = %q query = %q", r.Header.Get("Authorization"), r.URL.RawQuery)
			}
			w.Write([]byte(`{"data":[
				{"id":"P1","name":"Shop","access_token":"PT1","instagram_business_account":{"id":"1784","username":"shop","profile_picture_url":"https://img/p.jpg"}},
				{"id":"P2","name":"Other","access_token":"PT2"},
				{"id":"P3","name":"No token"}]}`))
		case r.URL.Path == "/v27.0/debug_token":
			if r.Header.Get("Authorization") != "Bearer APP|SEC" || q.Get("input_token") != "LONG" {
				t.Errorf("debug_token auth = %q input = %q", r.Header.Get("Authorization"), q.Get("input_token"))
			}
			w.Write([]byte(`{"data":{"granular_scopes":[
				{"scope":"pages_show_list","target_ids":["P1","P9"]},
				{"scope":"instagram_basic","target_ids":["1784"]}]}}`))
		case r.URL.Path == "/v27.0/P9":
			if r.Header.Get("Authorization") != "Bearer LONG" {
				t.Errorf("page fetch auth = %q", r.Header.Get("Authorization"))
			}
			w.Write([]byte(`{"id":"P9","name":"Business Page","access_token":"PT9","instagram_business_account":{"id":"1785","username":"biz"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := New(Config{FBGraphBase: srv.URL, Version: "v27.0", AppID: "APP", AppSecret: "SEC", HTTP: srv.Client()}, tokSrc{}, nil)
	pages, err := c.ExchangePages(context.Background(), "CODE", "https://cb")
	if err != nil {
		t.Fatal(err)
	}
	want := []meta.Page{{ID: "P1", Name: "Shop", Token: "PT1", IGUserID: "1784", IGUsername: "shop", IGPictureURL: "https://img/p.jpg"}, {ID: "P2", Name: "Other", Token: "PT2"}}
	want = append(want, meta.Page{ID: "P9", Name: "Business Page", Token: "PT9", IGUserID: "1785", IGUsername: "biz"})
	if len(pages) != 3 || pages[0] != want[0] || pages[1] != want[1] || pages[2] != want[2] {
		t.Fatalf("pages = %+v", pages)
	}
	// code, long-lived, /me/accounts, debug_token, then only the missing Page.
	if len(got) != 5 || got[4] != "/v27.0/P9" {
		t.Fatalf("calls = %v", got)
	}
}

func TestExchangePages_DebugTokenFailureKeepsListedPages(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v27.0/oauth/access_token":
			w.Write([]byte(`{"access_token":"T"}`))
		case "/v27.0/me/accounts":
			w.Write([]byte(`{"data":[{"id":"P1","name":"Shop","access_token":"PT1"}]}`))
		default:
			graphErr(w, 400, `{"error":{"code":100,"message":"no"}}`)
		}
	}))
	defer srv.Close()
	c := New(Config{FBGraphBase: srv.URL, Version: "v27.0", AppID: "APP", AppSecret: "SEC", HTTP: srv.Client()}, tokSrc{}, nil)
	pages, err := c.ExchangePages(context.Background(), "C", "https://cb")
	if err != nil || len(pages) != 1 || pages[0].ID != "P1" {
		t.Fatalf("pages = %+v, %v", pages, err)
	}
}

func TestExchangePages_ErrorHidesSecrets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		graphErr(w, 400, `{"error":{"code":100,"message":"bad code CODE for secret SEC"}}`)
	}))
	defer srv.Close()
	c := New(Config{FBGraphBase: srv.URL, Version: "v27.0", AppID: "APP", AppSecret: "SEC", HTTP: srv.Client()}, tokSrc{}, nil)
	_, err := c.ExchangePages(context.Background(), "CODE", "https://cb")
	if err == nil || strings.Contains(err.Error(), "SEC") || strings.Contains(err.Error(), "CODE") {
		t.Fatalf("err = %v", err)
	}
}
