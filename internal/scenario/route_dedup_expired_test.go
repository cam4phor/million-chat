package scenario

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/ingest"
)

// A route job retried after retention removed its message_dedup row (48 h)
// sees zero rows on the routed_at update. It logs that case on its own, not
// as "already routed", changes nothing and succeeds.
func TestRoute_DedupRowExpired(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	w := New(t)
	acct := w.Account("acct")
	wf, _ := w.Reel(acct, ReelOpts{DMKeyword: "LINK"})
	at := w.Clock.Now()
	w.DM(acct, "ann", "LINK")
	mid := fmt.Sprintf("mid_%d", w.mids)
	before := w.RunOf(wf, "ann")
	w.exec(`DELETE FROM message_dedup WHERE mid = $1`, mid)
	buf.Reset()

	entry := mustJSON(map[string]any{
		"sender": map[string]any{"id": "ann"}, "recipient": map[string]any{"id": w.igUserID(acct)},
		"timestamp": at.UnixMilli(),
		"message":   map[string]any{"mid": mid, "text": "LINK"},
	})
	if _, err := w.River.Insert(w.Ctx, ingest.RouteArgs{Source: "message", AccountID: w.igUserID(acct), Entry: []byte(entry)}, nil); err != nil {
		t.Fatal(err)
	}
	w.Clock.Advance(49 * time.Hour)
	w.workRouteJobs() // fails the test if the job returns an error

	if got := buf.String(); !strings.Contains(got, "dedup row expired") || strings.Contains(got, "already routed") {
		t.Fatalf("log = %q, want \"dedup row expired\" and not \"already routed\"", got)
	}
	if after := w.RunOf(wf, "ann"); after.State != before.State || after.Attempt != before.Attempt {
		t.Fatalf("replay moved the run: %+v -> %+v", before, after)
	}
}
