package graph

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

const (
	testToken = "TOK-secret-123"
	testIGID  = "17841400000"
)

type rec struct {
	mu     sync.Mutex
	method string
	path   string
	auth   string
	ctype  string
	rawURL string
	body   string
	calls  int
}

type tokSrc struct{}

func (tokSrc) Token(ctx context.Context, acct int64) (Cred, error) {
	return Cred{IGUserID: testIGID, Token: testToken}, nil
}

type obsCall struct {
	kind         string
	status, code int
	pct          float64
}

type obsRec struct {
	mu    sync.Mutex
	calls []obsCall
}

func (o *obsRec) Call(kind string, status, code int, pct float64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.calls = append(o.calls, obsCall{kind, status, code, pct})
}

// newServer starts an httptest server that records each request and runs h.
func newServer(t *testing.T, h func(w http.ResponseWriter, r *http.Request)) (*httptest.Server, *rec) {
	t.Helper()
	r := &rec{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.method, r.path, r.auth = req.Method, req.URL.Path, req.Header.Get("Authorization")
		r.ctype, r.rawURL, r.body = req.Header.Get("Content-Type"), req.URL.String(), string(b)
		r.calls++
		r.mu.Unlock()
		h(w, req)
	}))
	t.Cleanup(srv.Close)
	return srv, r
}

func newClient(srv *httptest.Server, obs Observer, timeout time.Duration) *Client {
	return New(Config{GraphBase: srv.URL, Version: "v27.0", HTTP: srv.Client(), CallTimeout: timeout}, tokSrc{}, obs)
}
