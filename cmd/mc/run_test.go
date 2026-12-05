package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/million-chat/mc/internal/store/storetest"
	"github.com/million-chat/mc/internal/web"
)

// testTokenKey is base64 of 32 bytes, for configs that need MC_TOKEN_KEY.
const testTokenKey = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestLoadConfig_Defaults(t *testing.T) {
	cfg, err := loadConfig(env(map[string]string{
		"DATABASE_URL": "postgres://u:p@h/db", "MC_APP_SECRET": "s3cret-value", "MC_VERIFY_TOKEN": "v3rify-value", "MC_TOKEN_KEY": testTokenKey, "MC_APP_ID": "app-1", "MC_PUBLIC_URL": "https://mc.example",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.StepWorkers != 200 || cfg.Addr != ":8080" {
		t.Fatalf("cfg = %+v, want 200 workers on :8080", cfg)
	}
}

func TestLoadConfig_Overrides(t *testing.T) {
	cfg, err := loadConfig(env(map[string]string{
		"DATABASE_URL": "x", "MC_APP_SECRET": "a", "MC_VERIFY_TOKEN": "b", "MC_TOKEN_KEY": testTokenKey, "MC_APP_ID": "app-1", "MC_PUBLIC_URL": "https://mc.example", "MC_STEP_WORKERS": "50", "MC_ADDR": ":9999",
	}))
	if err != nil || cfg.StepWorkers != 50 || cfg.Addr != ":9999" {
		t.Fatalf("cfg = %+v, err = %v", cfg, err)
	}
}

// A missing or bad setting is an error that names the variable and never
// repeats a value.
func TestLoadConfig_Errors(t *testing.T) {
	full := map[string]string{"DATABASE_URL": "postgres://u:hunter2@h/db", "MC_APP_SECRET": "topsecret", "MC_VERIFY_TOKEN": "tok", "MC_TOKEN_KEY": testTokenKey, "MC_APP_ID": "app-1", "MC_PUBLIC_URL": "https://mc.example"}
	for _, name := range []string{"DATABASE_URL", "MC_APP_SECRET", "MC_VERIFY_TOKEN", "MC_TOKEN_KEY", "MC_APP_ID", "MC_PUBLIC_URL"} {
		m := map[string]string{}
		for k, v := range full {
			if k != name {
				m[k] = v
			}
		}
		_, err := loadConfig(env(m))
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("without %s: err = %v, want it to name the variable", name, err)
		}
	}
	for _, bad := range []string{"0", "-3", "many"} {
		m := map[string]string{"MC_STEP_WORKERS": bad}
		for k, v := range full {
			m[k] = v
		}
		_, err := loadConfig(env(m))
		if err == nil || !strings.Contains(err.Error(), "MC_STEP_WORKERS") {
			t.Errorf("MC_STEP_WORKERS=%q: err = %v", bad, err)
		}
		for _, v := range full {
			if err != nil && strings.Contains(err.Error(), v) {
				t.Errorf("error repeats a setting value: %v", err)
			}
		}
	}
}

func TestHealthz(t *testing.T) {
	pool := storetest.FreshDB(t)
	var draining atomic.Bool
	h := web.Healthz(pool, &draining)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("healthy pool: %d, want 200", rec.Code)
	}
	draining.Store(true)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("draining: %d, want 503", rec.Code)
	}
	draining.Store(false)
	pool.Close()
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("closed pool: %d, want 503", rec.Code)
	}
}

func TestLoadConfig_DBMaxConns(t *testing.T) {
	base := map[string]string{"DATABASE_URL": "x", "MC_APP_SECRET": "a", "MC_VERIFY_TOKEN": "b", "MC_TOKEN_KEY": testTokenKey, "MC_APP_ID": "app-1", "MC_PUBLIC_URL": "https://mc.example"}
	cfg, err := loadConfig(env(base))
	if err != nil || cfg.DBMaxConns != 40 {
		t.Fatalf("default: %+v, %v", cfg, err)
	}
	base["MC_DB_MAX_CONNS"] = "75"
	if cfg, err = loadConfig(env(base)); err != nil || cfg.DBMaxConns != 75 {
		t.Fatalf("75: %+v, %v", cfg, err)
	}
	for _, bad := range []string{"0", "3", "x"} {
		base["MC_DB_MAX_CONNS"] = bad
		if _, err := loadConfig(env(base)); err == nil || !strings.Contains(err.Error(), "MC_DB_MAX_CONNS") {
			t.Errorf("%q: err = %v", bad, err)
		}
	}
}

func TestLoadConfig_LimitsFile(t *testing.T) {
	base := map[string]string{"DATABASE_URL": "x", "MC_APP_SECRET": "a", "MC_VERIFY_TOKEN": "b", "MC_TOKEN_KEY": testTokenKey, "MC_APP_ID": "app-1", "MC_PUBLIC_URL": "https://mc.example"}
	cfg, err := loadConfig(env(base))
	if err != nil || cfg.LimitsFile != "" {
		t.Fatalf("unset: cfg.LimitsFile = %q, err = %v", cfg.LimitsFile, err)
	}
	base["MC_LIMITS_FILE"] = "/etc/mc/limits.yaml"
	if cfg, err = loadConfig(env(base)); err != nil || cfg.LimitsFile != "/etc/mc/limits.yaml" {
		t.Fatalf("set: cfg.LimitsFile = %q, err = %v", cfg.LimitsFile, err)
	}
}

func TestRun_BadLimitsFileNamesFileNotContent(t *testing.T) {
	p := filepath.Join(t.TempDir(), "limits.yaml")
	if err := os.WriteFile(p, []byte("send_api: {per_second: 0}\nsecret_marker: hunter2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := run(context.Background(), config{LimitsFile: p})
	if err == nil || !strings.Contains(err.Error(), p) || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("err = %v, want it to name %s and not echo the content", err, p)
	}
}

func TestLoadConfig_TokenKey(t *testing.T) {
	base := map[string]string{"DATABASE_URL": "x", "MC_APP_SECRET": "a", "MC_VERIFY_TOKEN": "b", "MC_APP_ID": "app-1", "MC_PUBLIC_URL": "https://mc.example"}
	for _, bad := range []string{"", "c2hvcnQ=", "%%%not-base64%%%"} {
		m := map[string]string{"MC_TOKEN_KEY": bad}
		for k, v := range base {
			m[k] = v
		}
		_, err := loadConfig(env(m))
		if err == nil || !strings.Contains(err.Error(), "MC_TOKEN_KEY") {
			t.Errorf("MC_TOKEN_KEY=%q: err = %v, want it to name MC_TOKEN_KEY", bad, err)
		} else if bad != "" && strings.Contains(err.Error(), bad) {
			t.Errorf("error echoes the key value: %v", err)
		}
	}
	base["MC_TOKEN_KEY"] = testTokenKey
	cfg, err := loadConfig(env(base))
	if err != nil || len(cfg.TokenKey) != 32 {
		t.Fatalf("valid key: %+v, %v", cfg, err)
	}
}

func TestConfig_GraphDefaults(t *testing.T) {
	base := map[string]string{"DATABASE_URL": "x", "MC_APP_SECRET": "a", "MC_VERIFY_TOKEN": "b", "MC_TOKEN_KEY": testTokenKey, "MC_APP_ID": "app-1", "MC_PUBLIC_URL": "https://mc.example"}
	cfg, err := loadConfig(env(base))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AppID != "app-1" || cfg.GraphBase != "https://graph.instagram.com" || cfg.GraphVersion != "v27.0" ||
		cfg.IGOAuthURL != "https://www.instagram.com/oauth/authorize" || cfg.IGTokenURL != "https://api.instagram.com/oauth/access_token" ||
		cfg.FBGraphBase != "https://graph.facebook.com" || cfg.FBOAuthURL != "https://www.facebook.com/v27.0/dialog/oauth" || cfg.FBConfigID != "" {
		t.Fatalf("defaults = %+v", cfg)
	}
	base["MC_GRAPH_VERSION"], base["MC_GRAPH_BASE"] = "v99.0", "http://127.0.0.1:1"
	base["MC_IG_OAUTH_URL"], base["MC_IG_TOKEN_URL"] = "http://127.0.0.1:2/a", "http://127.0.0.1:3/t"
	cfg, err = loadConfig(env(base))
	if err != nil || cfg.GraphVersion != "v99.0" || cfg.GraphBase != "http://127.0.0.1:1" ||
		cfg.IGOAuthURL != "http://127.0.0.1:2/a" || cfg.IGTokenURL != "http://127.0.0.1:3/t" ||
		cfg.FBOAuthURL != "https://www.facebook.com/v99.0/dialog/oauth" {
		t.Fatalf("overrides = %+v, %v", cfg, err)
	}
	base["MC_FB_GRAPH_BASE"], base["MC_FB_OAUTH_URL"], base["MC_FB_CONFIG_ID"] = "http://127.0.0.1:4", "http://127.0.0.1:5/d", "cfg-1"
	cfg, err = loadConfig(env(base))
	if err != nil || cfg.FBGraphBase != "http://127.0.0.1:4" || cfg.FBOAuthURL != "http://127.0.0.1:5/d" || cfg.FBConfigID != "cfg-1" {
		t.Fatalf("facebook overrides = %+v, %v", cfg, err)
	}
}

func TestConfig_AdminListener(t *testing.T) {
	base := map[string]string{"DATABASE_URL": "x", "MC_APP_SECRET": "a", "MC_VERIFY_TOKEN": "b", "MC_TOKEN_KEY": testTokenKey, "MC_APP_ID": "app-1", "MC_PUBLIC_URL": "https://mc.example"}
	cfg, err := loadConfig(env(base))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AdminAddr != "127.0.0.1:8081" || cfg.AdminURL != "http://localhost:8081" || cfg.PublicURL != "https://mc.example" {
		t.Fatalf("defaults = %+v", cfg)
	}
	if webConfig(cfg).Secure {
		t.Error("http admin URL gives Secure cookies")
	}
	base["MC_ADMIN_ADDR"], base["MC_ADMIN_URL"] = "0.0.0.0:9000", "https://admin.example"
	if cfg, err = loadConfig(env(base)); err != nil || cfg.AdminAddr != "0.0.0.0:9000" || cfg.AdminURL != "https://admin.example" {
		t.Fatalf("overrides = %+v, %v", cfg, err)
	}
	if wc := webConfig(cfg); !wc.Secure || wc.AdminURL != "https://admin.example" || wc.PublicURL != "https://mc.example" || wc.AppSecret != "a" || wc.VerifyToken != "b" {
		t.Fatalf("webConfig = %+v", wc)
	}
}
