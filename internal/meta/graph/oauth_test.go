package graph

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta"
)

const (
	testAppID     = "APP-1"
	testAppSecret = "APPSECRET-xyz"
)

var oauthNow = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

func oauthClient(graphURL, tokenURL string) *Client {
	return New(Config{GraphBase: graphURL, Version: "v27.0", AppID: testAppID, AppSecret: testAppSecret,
		OAuthURL: "https://auth.example.test/oauth/authorize", TokenURL: tokenURL, Now: func() time.Time { return oauthNow }},
		tokSrc{}, nil)
}

func TestAuthorizeURL(t *testing.T) {
	u, err := url.Parse(oauthClient("http://g", "http://t").AuthorizeURL("STATE1", "https://app.test/cb"))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Host != "auth.example.test" || u.Path != "/oauth/authorize" ||
		q.Get("client_id") != testAppID || q.Get("redirect_uri") != "https://app.test/cb" ||
		q.Get("response_type") != "code" || q.Get("state") != "STATE1" ||
		q.Get("scope") != "instagram_business_basic,instagram_business_manage_messages,instagram_business_manage_comments" {
		t.Errorf("url = %s", u)
	}
	if strings.Contains(u.String(), testAppSecret) {
		t.Error("authorize URL carries the app secret")
	}
}

func TestExchangeCode(t *testing.T) {
	var gotForm, gotQuery url.Values
	var methods []string
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method+" "+r.URL.Path)
		_ = r.ParseForm()
		gotForm = r.PostForm
		fmt.Fprint(w, `{"access_token":"SHORT-tok","user_id":"17841"}`)
	}))
	t.Cleanup(tokenSrv.Close)
	graphSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method+" "+r.URL.Path)
		gotQuery = r.URL.Query()
		fmt.Fprint(w, `{"access_token":"LONG-tok","token_type":"bearer","expires_in":5184000}`)
	}))
	t.Cleanup(graphSrv.Close)

	g, err := oauthClient(graphSrv.URL, tokenSrv.URL+"/oauth/access_token").ExchangeCode(t.Context(), "CODE1", "https://app.test/cb")
	if err != nil {
		t.Fatal(err)
	}
	if g.Token != "LONG-tok" || !g.ExpiresAt.Equal(oauthNow.Add(5184000*time.Second)) {
		t.Errorf("grant = %+v", g)
	}
	if strings.Join(methods, ",") != "POST /oauth/access_token,GET /access_token" {
		t.Errorf("calls = %v", methods)
	}
	for k, v := range map[string]string{"client_id": testAppID, "client_secret": testAppSecret, "grant_type": "authorization_code",
		"redirect_uri": "https://app.test/cb", "code": "CODE1"} {
		if gotForm.Get(k) != v {
			t.Errorf("form %s = %q, want %q", k, gotForm.Get(k), v)
		}
	}
	for k, v := range map[string]string{"grant_type": "ig_exchange_token", "client_secret": testAppSecret, "access_token": "SHORT-tok"} {
		if gotQuery.Get(k) != v {
			t.Errorf("query %s = %q, want %q", k, gotQuery.Get(k), v)
		}
	}
}

// Meta can echo a request in an error; neither the secret nor the tokens may
// reach the returned error.
func TestExchangeCode_ErrorsLeakNothing(t *testing.T) {
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"access_token":"SHORT-tok","user_id":"1"}`)
	}))
	t.Cleanup(tokenSrv.Close)
	graphSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		fmt.Fprintf(w, `{"error":{"code":100,"message":"bad %s and %s"}}`, testAppSecret, "SHORT-tok")
	}))
	t.Cleanup(graphSrv.Close)
	_, err := oauthClient(graphSrv.URL, tokenSrv.URL).ExchangeCode(t.Context(), "C", "https://app.test/cb")
	if err == nil {
		t.Fatal("want an error")
	}
	for _, s := range []string{testAppSecret, "SHORT-tok"} {
		if strings.Contains(err.Error(), s) {
			t.Errorf("error leaks %q: %v", s, err)
		}
	}
}

// A transport failure must not echo the URL, which carries the secret.
func TestExchangeCode_TransportErrorHasNoURL(t *testing.T) {
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"access_token":"SHORT-tok","user_id":"1"}`)
	}))
	t.Cleanup(tokenSrv.Close)
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	_, err := oauthClient(deadURL, tokenSrv.URL).ExchangeCode(t.Context(), "C", "https://app.test/cb")
	if err == nil || strings.Contains(err.Error(), testAppSecret) || strings.Contains(err.Error(), "SHORT-tok") || strings.Contains(err.Error(), deadURL) {
		t.Fatalf("err = %v", err)
	}
	if _, ok := err.(*meta.GraphError); !ok {
		t.Errorf("err type = %T", err)
	}
}

func TestRefreshToken(t *testing.T) {
	srv, r := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"access_token":"NEW-tok","token_type":"bearer","expires_in":5000000}`)
	})
	g, err := oauthClient(srv.URL, "http://unused").RefreshToken(t.Context(), "OLD-tok")
	if err != nil || g.Token != "NEW-tok" || !g.ExpiresAt.Equal(oauthNow.Add(5000000*time.Second)) {
		t.Fatalf("grant = %+v, err %v", g, err)
	}
	q := mustQuery(t, r.rawURL)
	if r.method != "GET" || r.path != "/refresh_access_token" || q.Get("grant_type") != "ig_refresh_token" || q.Get("access_token") != "OLD-tok" {
		t.Errorf("request = %s %s", r.method, r.rawURL)
	}
}

func TestExchangeCode_WrappedShortToken(t *testing.T) {
	var gotShort string
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[{"access_token":"WRAPPED-tok","user_id":"1","permissions":"a"}]}`)
	}))
	t.Cleanup(tokenSrv.Close)
	graphSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotShort = r.URL.Query().Get("access_token")
		fmt.Fprint(w, `{"access_token":"LONG-tok","expires_in":100}`)
	}))
	t.Cleanup(graphSrv.Close)
	g, err := oauthClient(graphSrv.URL, tokenSrv.URL).ExchangeCode(t.Context(), "C", "https://app.test/cb")
	if err != nil || g.Token != "LONG-tok" || gotShort != "WRAPPED-tok" {
		t.Fatalf("grant = %+v, short = %q, err = %v", g, gotShort, err)
	}
}

func TestGrant_NoExpiryIsError(t *testing.T) {
	for _, body := range []string{`{"access_token":"T"}`, `{"access_token":"T","expires_in":0}`} {
		srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) })
		g, err := oauthClient(srv.URL, "http://unused").RefreshToken(t.Context(), "OLD")
		if _, ok := err.(*meta.GraphError); !ok || g.Token != "" {
			t.Errorf("%s: grant = %+v, err = %v", body, g, err)
		}
	}
}
