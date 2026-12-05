package limits

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/engine"
)

func writeFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "limits.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDefault_MatchesSlice1Values(t *testing.T) {
	want := Limits{
		PrivateReplyStartPerHour: 110, PrivateReplyRampPerHour: 50, PrivateReplyCeilingHour: 750, PrivateReplyFloorHour: 100,
		SendAPIPerSecond: 100, CommentReplyPerHour: 120, ProfileReadPerHour: 200, ConvReadPerSecond: 2,
		RampHoldAfterThrottle: 24 * time.Hour, WindowMargin: 23 * time.Hour, GreetingDeadline: 156 * time.Hour,
		ButtonLifetime: 7 * 24 * time.Hour, PublicReplySlot: 60 * time.Second, FollowCheckSlot: 5 * time.Second,
		DeliveryCheckWait: 30 * time.Second, ThrottleBackoff: 90 * time.Second, ThrottleBackoffMax: 600 * time.Second,
		Code368Pause: 24 * time.Hour, RepeatCommentResend: time.Hour,
		RetryBackoff: 30 * time.Second, RetryBackoffMax: 10 * time.Minute, MaxRetries: 6,
		Retention: Retention{
			CommentPayload: 72 * time.Hour, Comments: 14 * 24 * time.Hour, Runs: 14 * 24 * time.Hour,
			RunEvents: 14 * 24 * time.Hour, DeadLetters: 14 * 24 * time.Hour, Contacts: 14 * 24 * time.Hour,
			MessageDedup: 48 * time.Hour, OAuthStates: time.Hour, LoginFailures: 24 * time.Hour,
			SessionsIdle: 7 * 24 * time.Hour,
		},
	}
	if got := Default(); got != want {
		t.Fatalf("Default() = %+v\nwant %+v", got, want)
	}
}

// The engine vars initialise to literals; this keeps them from drifting away
// from the embedded file.
func TestDefault_MatchesEngineInitialValues(t *testing.T) {
	d := Default()
	got := Limits{
		engine.PrivateReplyStartPerHour, engine.PrivateReplyRampPerHour, engine.PrivateReplyCeilingHour, engine.PrivateReplyFloorHour,
		engine.SendAPIPerSecond, engine.CommentReplyPerHour, engine.ProfileReadPerHour, engine.ConvReadPerSecond,
		engine.RampHoldAfterThrottle, engine.WindowMargin, engine.GreetingDeadline, engine.ButtonLifetime,
		engine.PublicReplySlot, engine.FollowCheckSlot, engine.DeliveryCheckWait, engine.ThrottleBackoff,
		engine.ThrottleBackoffMax, engine.Code368Pause, engine.RepeatCommentResend, engine.RetryBackoff,
		engine.RetryBackoffMax, engine.MaxRetries, d.Retention,
	}
	if got != d {
		t.Fatalf("engine vars %+v\nembedded   %+v", got, d)
	}
}

func TestLoad_PartialFileOverlays(t *testing.T) {
	got, err := Load(writeFile(t, "private_reply: {ceiling_per_hour: 500}\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := Default()
	want.PrivateReplyCeilingHour = 500
	if got != want {
		t.Fatalf("got %+v want %+v", got, want)
	}
}

func TestLoad_EmptyFileIsDefaults(t *testing.T) {
	got, err := Load(writeFile(t, "# nothing\n"))
	if err != nil || got != Default() {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestLoad_Rejects(t *testing.T) {
	for name, tc := range map[string]struct{ yaml, key string }{
		"ceiling above 750":   {"private_reply: {ceiling_per_hour: 751}", "private_reply.ceiling_per_hour must be at most 750"},
		"start above ceiling": {"private_reply: {ceiling_per_hour: 105}", "private_reply.start_per_hour"},
		"floor above start":   {"private_reply: {floor_per_hour: 300}", "private_reply.floor_per_hour"},
		"zero rate":           {"send_api: {per_second: 0}", "send_api.per_second"},
		"negative rate":       {"conv_read: {per_second: -1}", "conv_read.per_second"},
		"negative duration":   {"timings: {greeting_deadline: -1h}", "timings.greeting_deadline"},
		"zero duration":       {"timings: {retry_backoff: 0s}", "timings.retry_backoff"},
		"malformed duration":  {"timings: {window_margin: soon}", "timings.window_margin"},
		"zero max retries":    {"timings: {max_retries: 0}", "timings.max_retries"},
		"unknown key":         {"private_reply: {ceilng_per_hour: 500}", "ceilng_per_hour"},
		"unknown section":     {"bogus: {x: 1}", "bogus"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(writeFile(t, tc.yaml))
			if err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("err = %v, want it to name %q", err, tc.key)
			}
		})
	}
}

func TestLoad_MissingFileNamesFileOnly(t *testing.T) {
	p := filepath.Join(t.TempDir(), "absent.yaml")
	_, err := Load(p)
	if err == nil || !strings.Contains(err.Error(), p) {
		t.Fatalf("err = %v, want it to name %s", err, p)
	}
}

func TestApply_SetsEngineVars(t *testing.T) {
	orig := Default()
	t.Cleanup(func() { Apply(orig) })
	l := orig
	l.PrivateReplyCeilingHour = 500
	l.GreetingDeadline = time.Hour
	l.MaxRetries = 3
	Apply(l)
	if engine.PrivateReplyCeilingHour != 500 || engine.GreetingDeadline != time.Hour || engine.MaxRetries != 3 {
		t.Fatal("Apply did not set the engine vars")
	}
}

func TestLoad_RetentionOverlayAndValidation(t *testing.T) {
	got, err := Load(writeFile(t, "retention: {message_dedup: 1h}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Retention.MessageDedup != time.Hour || got.Retention.Runs != 14*24*time.Hour {
		t.Fatalf("Retention = %+v", got.Retention)
	}
	_, err = Load(writeFile(t, "retention: {sessions_idle: 0s}\n"))
	if err == nil || !strings.Contains(err.Error(), "retention.sessions_idle must be greater than 0") {
		t.Fatalf("err = %v", err)
	}
}
