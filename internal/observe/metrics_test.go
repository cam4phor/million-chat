package observe_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/million-chat/mc/internal/ingest"
	"github.com/million-chat/mc/internal/observe"
	"github.com/million-chat/mc/internal/scenario"
)

func scrape(t *testing.T, m *observe.Metrics) string {
	t.Helper()
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	b, _ := io.ReadAll(rec.Body)
	return string(b)
}

func TestMetrics_Registered(t *testing.T) {
	m := observe.New()
	m.WebhookRequest(200, time.Millisecond)
	m.DeadLetter()
	m.StepOutcome("link", "Done")
	m.StepOutcome("greeting", "Uncertain")
	m.Resubscribed()
	m.Call("send", 200, 0, 91)
	m.SetSnapshot(observe.Snapshot{
		DispatcherLag: 3,
		Paused:        []observe.PausedAccount{{Account: 7, Reason: "code_368"}},
		TokenExpires:  map[int64]float64{7: 1000},
		SentToday:     map[int64]int{7: 5},
	})
	out := scrape(t, m)
	for _, name := range observe.MetricNames {
		if !strings.Contains(out, name) {
			t.Errorf("metric %s missing from /metrics", name)
		}
	}
	for _, want := range []string{
		`mc_account_paused{account_id="7",reason="code_368"} 1`,
		`mc_meta_app_usage_percent 91`,
		`mc_messages_sent_today{account_id="7"} 5`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("want %q in output", want)
		}
	}
	// A lifted pause disappears on the next snapshot.
	m.SetSnapshot(observe.Snapshot{})
	if strings.Contains(scrape(t, m), `mc_account_paused{`) {
		t.Error("lifted pause still exported")
	}
	// An unknown usage (-1) leaves the gauge alone.
	m.Call("send", 200, 0, -1)
	if !strings.Contains(scrape(t, m), "mc_meta_app_usage_percent 91") {
		t.Error("usage -1 changed the gauge")
	}
}

func TestWebhookMetrics(t *testing.T) {
	w := scenario.New(t)
	w.Account("creator")
	m := observe.New()
	h := ingest.NewHandler(ingest.Config{AppSecret: w.AppSecret, VerifyToken: w.VerifyToken, Observer: m}, w.Pool, w.Clock, w.River)
	body := `{"object":"instagram","entry":[{"id":"creator","time":1700000000,"changes":[{"field":"comments","value":{"id":"c1","text":"hi","from":{"id":"ann"},"media":{"id":"m1"}}}]}]}`
	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewBufferString(body))
	req.Header.Set("X-Hub-Signature-256", w.Sign(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("code %d", rec.Code)
	}
	out := scrape(t, m)
	if !strings.Contains(out, `mc_webhook_requests_total{code="200"} 1`) {
		t.Errorf("no 200 count:\n%s", out)
	}
	if !strings.Contains(out, "mc_webhook_duration_seconds_count 1") {
		t.Error("no duration observation")
	}
	// An entry for an unknown account is dead-lettered.
	bad := `{"object":"instagram","entry":[{"id":"nobody","time":1,"changes":[]}]}`
	req = httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewBufferString(bad))
	req.Header.Set("X-Hub-Signature-256", w.Sign(bad))
	h.ServeHTTP(httptest.NewRecorder(), req)
	if !strings.Contains(scrape(t, m), "mc_dead_letters_total 1") {
		t.Error("dead letter not counted")
	}
}

func TestQuerySnapshot(t *testing.T) {
	w := scenario.New(t)
	acct := w.Account("creator")
	now := w.Clock.Now()
	w.Pool.Exec(w.Ctx, `UPDATE ig_accounts SET token_expires_at = $2 WHERE id = $1`, acct, now.Add(2*time.Hour))
	wf, media := w.Reel(acct, scenario.ReelOpts{})
	_ = wf
	w.Comment(acct, media, "ann", "hi")
	var runID int64
	if err := w.Pool.QueryRow(w.Ctx, `SELECT id FROM runs LIMIT 1`).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	for _, s := range []struct{ step, state string }{{"greeting", "sent"}, {"follow_check", "sent"}, {"link", "failed"}} {
		if _, err := w.Pool.Exec(w.Ctx, `INSERT INTO run_steps (run_id, step, attempt, state, done_at) VALUES ($1,$2,1,$3,$4)`, runID, s.step, s.state, now); err != nil {
			t.Fatal(err)
		}
	}
	// A step sent before UTC midnight does not count.
	if _, err := w.Pool.Exec(w.Ctx, `INSERT INTO run_steps (run_id, step, attempt, state, done_at) VALUES ($1,'public_reply',1,'sent',$2)`, runID, now.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	w.Pool.Exec(w.Ctx, `INSERT INTO run_events (run_id, step, attempt, kind, code, at) VALUES ($1,'link',1,'pause_account',368,$2)`, runID, now)
	// A queued run due 20 s ago on an unpaused bucket.
	w.Pool.Exec(w.Ctx, `UPDATE rate_buckets SET paused_until = NULL, next_slot = $2 WHERE ig_account_id = $1 AND limit_kind <> 'all'`, acct, now.Add(-30*time.Second))
	w.Pool.Exec(w.Ctx, `UPDATE runs SET state = 'Queued', due_at = $1`, now.Add(-20*time.Second))

	s, err := observe.QuerySnapshot(w.Ctx, w.Pool, now)
	if err != nil {
		t.Fatal(err)
	}
	if s.DispatcherLag < 19.9 || s.DispatcherLag > 20.1 {
		t.Errorf("lag = %v, want 20", s.DispatcherLag)
	}
	// An account-wide pause removes the run from the lag and shows as paused.
	w.Pool.Exec(w.Ctx, `UPDATE rate_buckets SET paused_until = $2 WHERE ig_account_id = $1 AND limit_kind = 'all'`, acct, now.Add(time.Hour))
	s, err = observe.QuerySnapshot(w.Ctx, w.Pool, now)
	if err != nil {
		t.Fatal(err)
	}
	if s.DispatcherLag != 0 {
		t.Errorf("paused lag = %v, want 0", s.DispatcherLag)
	}
	if got := s.SentToday[acct]; got != 1 {
		t.Errorf("sent today = %d, want 1 (greeting only: reads, failures and yesterday excluded)", got)
	}
	if got := s.TokenExpires[acct]; got != 7200 {
		t.Errorf("token expires = %v, want 7200", got)
	}
	if len(s.Paused) != 1 || s.Paused[0].Account != acct || s.Paused[0].Reason != "code_368" {
		t.Errorf("paused = %+v", s.Paused)
	}
}

func TestAlertsFile(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/prometheus/alerts.yml")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Groups []struct {
			Rules []struct {
				Alert string `yaml:"alert"`
				Expr  string `yaml:"expr"`
			} `yaml:"rules"`
		} `yaml:"groups"`
	}
	if err := yaml.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	for _, n := range observe.MetricNames {
		known[n] = true
	}
	have := map[string]bool{}
	re := regexp.MustCompile(`mc_[a-z_]+`)
	for _, g := range f.Groups {
		for _, r := range g.Rules {
			have[r.Alert] = true
			if r.Expr == "" {
				t.Errorf("%s: empty expr", r.Alert)
			}
			for _, n := range re.FindAllString(r.Expr, -1) {
				if !known[n] {
					t.Errorf("%s: expr uses unknown metric %s", r.Alert, n)
				}
			}
		}
	}
	for _, a := range []string{"WebhookServerErrors", "DeadLetters", "DispatcherLag", "DeliveryUncertainRatio",
		"TokenExpiringSoon", "MetaAppUsageHigh", "AccountPaused", "AccountResubscribed", "InboxGuard"} {
		if !have[a] {
			t.Errorf("alert %s missing", a)
		}
	}
}
