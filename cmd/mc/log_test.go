package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/million-chat/mc/internal/meta/graph"
	"github.com/million-chat/mc/internal/observe"
)

func TestLogger_NoSecrets(t *testing.T) {
	var buf bytes.Buffer
	l := observe.NewLogger(&buf)
	cfg := config{DatabaseURL: "postgres://u:dbpass-xyz@h/db", AppSecret: "secret-app-xyz", VerifyToken: "verify-xyz",
		TokenKey: []byte("key-bytes-xyz-key-bytes-xyz-1234"), AppID: "app-1", Addr: ":8080"}
	gc := graph.Config{GraphBase: "http://g", Version: "v1", AppID: "app-1", AppSecret: "graph-secret-xyz"}
	l.Info("cfg", "config", cfg, "graph", gc, "comment_id", "c1", "run_id", 4)
	out := buf.String()
	for _, s := range []string{"dbpass-xyz", "secret-app-xyz", "verify-xyz", "key-bytes-xyz", "graph-secret-xyz", "MC_TOKEN"} {
		if strings.Contains(out, s) {
			t.Errorf("log leaks %q: %s", s, out)
		}
	}
	for _, s := range []string{`"comment_id":"c1"`, `"run_id":4`, `"Addr":":8080"`, `"AppID":"app-1"`} {
		if !strings.Contains(out, s) {
			t.Errorf("log lacks %s: %s", s, out)
		}
	}
}
