package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/store/storetest"
)

// runWith serves the public routes on one listener and the admin routes on
// the other, and returns nil after a graceful stop when ctx is cancelled.
func TestRunWith_TwoListeners(t *testing.T) {
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	t.Cleanup(func() { slog.SetDefault(prev) })

	pool := storetest.MigratedDB(t)
	cfg, err := loadConfig(env(map[string]string{
		"DATABASE_URL": storetest.WithDatabase(pool.Config().ConnConfig.Database), "MC_APP_SECRET": "a", "MC_VERIFY_TOKEN": "b",
		"MC_TOKEN_KEY": testTokenKey, "MC_APP_ID": "app-1", "MC_PUBLIC_URL": "https://mc.example", "MC_DB_MAX_CONNS": "8",
		"MC_GRAPH_BASE": "http://127.0.0.1:1", // never dialled: no account is connected
	}))
	if err != nil {
		t.Fatal(err)
	}
	pub, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	adm, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runWith(ctx, cfg, pub, adm, runOpts{}) }()

	get := func(ln net.Listener, path string) int {
		t.Helper()
		c := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := c.Get("http://" + ln.Addr().String() + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, c := range []struct {
		ln   net.Listener
		path string
		want int
	}{
		{pub, "/healthz", 200}, {adm, "/healthz", 200},
		{pub, "/api/accounts", 404}, {pub, "/login", 404},
		{pub, "/metrics", 404}, {adm, "/metrics", 200}, {adm, "/api/accounts", 401}, {adm, "/login", 200}, {adm, "/webhook", 303},
	} {
		if got := get(c.ln, c.path); got != c.want {
			t.Errorf("%s %s = %d, want %d", c.ln.Addr(), c.path, got, c.want)
		}
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runWith = %v, want nil after a graceful stop", err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("runWith did not return after cancel")
	}
}
