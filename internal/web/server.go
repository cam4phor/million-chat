// Package web serves million-chat's two HTTP listeners (design §9.1, §9.5):
// the public one Meta calls (/webhook, /meta/*, /healthz) and the admin one
// on localhost (the UI, /api, /auth, /metrics, /healthz).
package web

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/million-chat/mc/internal/clock"
	"github.com/million-chat/mc/internal/ingest"
	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/observe"
	"github.com/million-chat/mc/internal/secret"
)

// Config is the web layer's share of `mc run`'s settings.
type Config struct {
	AppSecret, VerifyToken string
	AdminURL               string // MC_ADMIN_URL: where the admin UI is reached
	PublicURL              string // MC_PUBLIC_URL: where Meta reaches /webhook and /meta/*
	Secure                 bool   // cookies carry Secure: AdminURL starts with https://
}

// Deps is everything the handlers use.
type Deps struct {
	Pool     *pgxpool.Pool
	Clock    clock.Clock
	River    *river.Client[pgx.Tx]
	Meta     meta.Meta
	Accounts meta.Accounts
	// Pages links Facebook Pages for sending; nil hides the feature.
	Pages meta.Pages
	Box   *secret.Box
	Cfg   Config
	// Draining turns both listeners' /healthz to 503 during shutdown; nil
	// means never draining.
	Draining *atomic.Bool
	// Metrics is optional: nil serves no /metrics and records nothing.
	Metrics *observe.Metrics
}

//go:embed templates/*.html
var templatesFS embed.FS

//go:embed static
var staticFS embed.FS

// server holds the admin handlers.
type server struct {
	d     Deps
	svc   *Service
	pages map[string]*template.Template
}

// PublicHandler serves only what Meta must reach: GET/POST /webhook,
// /meta/* and GET /healthz. Everything else is 404.
func PublicHandler(d Deps) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", Healthz(d.Pool, d.Draining))
	icfg := ingest.Config{AppSecret: []byte(d.Cfg.AppSecret), VerifyToken: d.Cfg.VerifyToken}
	if d.Metrics != nil {
		icfg.Observer = d.Metrics
	}
	mux.Handle("/webhook", ingest.NewHandler(icfg, d.Pool, d.Clock, d.River))
	registerMeta(mux, NewService(d), d)
	return mux
}

// AdminHandler serves the UI, /api, /auth and GET /healthz. Every /api route
// and UI page needs a session, and every write a CSRF token (design §9.5).
func AdminHandler(d Deps) http.Handler {
	s := &server{d: d, svc: NewService(d), pages: parsePages()}
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", Healthz(d.Pool, d.Draining))
	static, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	// Prometheus scrapes this from localhost or the compose network: no
	// session. The public listener never serves it.
	if d.Metrics != nil {
		mux.Handle("GET /metrics", d.Metrics.Handler())
	}

	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /auth/login", s.login)
	mux.Handle("POST /auth/logout", s.page(http.HandlerFunc(s.logout)))

	mux.Handle("GET /auth/instagram/start", s.page(http.HandlerFunc(s.connectStart)))
	mux.Handle("GET /auth/instagram/callback", s.page(http.HandlerFunc(s.connectCallback)))
	mux.Handle("POST /api/accounts/{id}/disconnect", s.api(http.HandlerFunc(s.disconnect)))
	mux.Handle("GET /auth/facebook/start", s.page(http.HandlerFunc(s.pageStart)))
	mux.Handle("GET /auth/facebook/callback", s.page(http.HandlerFunc(s.pageCallback)))
	mux.Handle("POST /settings/accounts/{id}/page/unlink", s.page(http.HandlerFunc(s.unlinkPage)))
	s.registerAPI(mux)

	s.registerPages(mux)

	// Fallbacks: an unknown path still needs a session (and a CSRF token on
	// writes) before it learns it is unknown.
	mux.Handle("/api/", s.api(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})))
	mux.Handle("/", s.page(http.NotFoundHandler()))
	return secureHeaders(mux)
}

// secureHeaders keeps admin pages out of frames and off other origins' scripts.
func secureHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' https: data:; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		h.ServeHTTP(w, r)
	})
}

// Healthz answers 200 when the pool pings, 503 otherwise or while draining.
func Healthz(pool *pgxpool.Pool, draining *atomic.Bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if draining != nil && draining.Load() {
			http.Error(w, "shutting down", http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := pool.Ping(ctx); err != nil {
			http.Error(w, "database unreachable", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
}

// pageData is what every template gets. CSRF is the session's token for
// signed-in pages and the pre-session token on the login page.
type pageData struct {
	Title    string
	CSRF     string
	SignedIn bool
	Error    string
	Data     any
	// Facebook shows Connect with Facebook (the Pages client is set).
	Facebook bool
}

// parsePages builds one template set per page: layout.html plus the page.
func parsePages() map[string]*template.Template {
	names, err := fs.Glob(templatesFS, "templates/*.html")
	if err != nil {
		panic(err)
	}
	pages := map[string]*template.Template{}
	for _, n := range names {
		name := n[len("templates/") : len(n)-len(".html")]
		if name == "layout" {
			continue
		}
		pages[name] = template.Must(template.ParseFS(templatesFS, "templates/layout.html", n))
	}
	return pages
}

// render writes a page, or a 500 if it fails to execute.
func (s *server) render(w http.ResponseWriter, status int, name string, p pageData) {
	var buf bytes.Buffer
	if err := s.pages[name].ExecuteTemplate(&buf, "layout", p); err != nil {
		slog.Error("web: render", "page", name, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

// writeJSON writes v as JSON with status.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError writes the API's error shape: {"error": "<plain words>"}.
func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
