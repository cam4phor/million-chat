package main

import (
	"errors"
	"fmt"
	"log/slog"
	"strconv"

	"github.com/million-chat/mc/internal/secret"
)

// config is the whole of `mc run`'s settings. It comes from the environment
// only; values are never printed.
type config struct {
	DatabaseURL string
	AppSecret   string
	VerifyToken string
	TokenKey    []byte // MC_TOKEN_KEY, base64 of 32 bytes: encrypts stored Instagram tokens (design §9.5)
	StepWorkers int    // MC_STEP_WORKERS, default 200 (design §3.2)
	Addr        string // MC_ADDR, default :8080: the public listener (/webhook, /meta/*, /healthz)
	AdminAddr   string // MC_ADMIN_ADDR, default 127.0.0.1:8081: the UI, /api, /auth, /metrics, /healthz
	AdminURL    string // MC_ADMIN_URL, default http://localhost:8081; https:// makes cookies Secure
	PublicURL   string // MC_PUBLIC_URL, required: where Meta reaches the public listener
	DBMaxConns  int    // MC_DB_MAX_CONNS, default 40
	LimitsFile  string // MC_LIMITS_FILE, optional; embedded defaults when unset (design §9.4)

	AppID        string // MC_APP_ID, required: the Meta app's Instagram Login client id
	GraphBase    string // MC_GRAPH_BASE, default https://graph.instagram.com
	GraphVersion string // MC_GRAPH_VERSION, default v27.0
	IGOAuthURL   string // MC_IG_OAUTH_URL, default https://www.instagram.com/oauth/authorize
	IGTokenURL   string // MC_IG_TOKEN_URL, default https://api.instagram.com/oauth/access_token
	FBGraphBase  string // MC_FB_GRAPH_BASE, default https://graph.facebook.com: Page sends and Facebook Login
	FBOAuthURL   string // MC_FB_OAUTH_URL, default https://www.facebook.com/{MC_GRAPH_VERSION}/dialog/oauth
	FBConfigID   string // MC_FB_CONFIG_ID, optional: a Facebook Login for Business configuration id
}

// LogValue logs the non-secret settings; the database URL (it holds a
// password), app secret, verify token and token key are redacted.
func (c config) LogValue() slog.Value {
	const r = "[redacted]"
	return slog.GroupValue(slog.String("DatabaseURL", r), slog.String("AppSecret", r), slog.String("VerifyToken", r),
		slog.String("TokenKey", r), slog.Int("StepWorkers", c.StepWorkers), slog.String("Addr", c.Addr),
		slog.String("AdminAddr", c.AdminAddr), slog.String("AdminURL", c.AdminURL), slog.String("PublicURL", c.PublicURL),
		slog.Int("DBMaxConns", c.DBMaxConns), slog.String("LimitsFile", c.LimitsFile), slog.String("AppID", c.AppID),
		slog.String("GraphBase", c.GraphBase), slog.String("GraphVersion", c.GraphVersion),
		slog.String("IGOAuthURL", c.IGOAuthURL), slog.String("IGTokenURL", c.IGTokenURL),
		slog.String("FBGraphBase", c.FBGraphBase), slog.String("FBOAuthURL", c.FBOAuthURL), slog.String("FBConfigID", c.FBConfigID))
}

// loadConfig reads the settings through getenv. An error names the variable,
// never its value.
func loadConfig(getenv func(string) string) (config, error) {
	cfg := config{
		DatabaseURL: getenv("DATABASE_URL"),
		AppSecret:   getenv("MC_APP_SECRET"),
		VerifyToken: getenv("MC_VERIFY_TOKEN"),
		StepWorkers: 200,
		Addr:        ":8080",
		AdminAddr:   orDefault(getenv("MC_ADMIN_ADDR"), "127.0.0.1:8081"),
		AdminURL:    orDefault(getenv("MC_ADMIN_URL"), "http://localhost:8081"),
		PublicURL:   getenv("MC_PUBLIC_URL"),
		DBMaxConns:  40,
		LimitsFile:  getenv("MC_LIMITS_FILE"),

		AppID:        getenv("MC_APP_ID"),
		GraphBase:    orDefault(getenv("MC_GRAPH_BASE"), "https://graph.instagram.com"),
		GraphVersion: orDefault(getenv("MC_GRAPH_VERSION"), "v27.0"),
		IGOAuthURL:   orDefault(getenv("MC_IG_OAUTH_URL"), "https://www.instagram.com/oauth/authorize"),
		IGTokenURL:   orDefault(getenv("MC_IG_TOKEN_URL"), "https://api.instagram.com/oauth/access_token"),
		FBGraphBase:  orDefault(getenv("MC_FB_GRAPH_BASE"), "https://graph.facebook.com"),
		FBOAuthURL:   getenv("MC_FB_OAUTH_URL"),
		FBConfigID:   getenv("MC_FB_CONFIG_ID"),
	}
	if cfg.FBOAuthURL == "" {
		cfg.FBOAuthURL = "https://www.facebook.com/" + cfg.GraphVersion + "/dialog/oauth"
	}
	var errs []error
	for _, v := range []struct{ name, val string }{
		{"DATABASE_URL", cfg.DatabaseURL}, {"MC_APP_SECRET", cfg.AppSecret}, {"MC_VERIFY_TOKEN", cfg.VerifyToken}, {"MC_APP_ID", cfg.AppID},
		{"MC_PUBLIC_URL", cfg.PublicURL},
	} {
		if v.val == "" {
			errs = append(errs, fmt.Errorf("%s is not set", v.name))
		}
	}
	if k := getenv("MC_TOKEN_KEY"); k == "" {
		errs = append(errs, errors.New("MC_TOKEN_KEY is not set"))
	} else if key, err := secret.ParseKey(k); err != nil {
		errs = append(errs, errors.New("MC_TOKEN_KEY must be base64 of exactly 32 bytes"))
	} else {
		cfg.TokenKey = key
	}
	if s := getenv("MC_STEP_WORKERS"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			errs = append(errs, errors.New("MC_STEP_WORKERS must be a whole number of at least 1"))
		} else {
			cfg.StepWorkers = n
		}
	}
	if s := getenv("MC_DB_MAX_CONNS"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 4 {
			errs = append(errs, errors.New("MC_DB_MAX_CONNS must be a whole number of at least 4"))
		} else {
			cfg.DBMaxConns = n
		}
	}
	if a := getenv("MC_ADDR"); a != "" {
		cfg.Addr = a
	}
	return cfg, errors.Join(errs...)
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
